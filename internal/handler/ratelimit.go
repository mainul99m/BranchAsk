package handler

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultRateLimitMaxEntries = 10000

type rateEntry struct {
	count   int
	resetAt time.Time
}

// ipRateLimiter is a bounded, concurrency-safe per-IP fixed-window rate limiter.
type ipRateLimiter struct {
	limit       int
	window      time.Duration
	maxEntries  int
	mu          sync.Mutex
	entries     map[string]*rateEntry
	lastCleanup time.Time
}

func newIPRateLimiter(limit int, window time.Duration) *ipRateLimiter {
	if limit < 1 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &ipRateLimiter{
		limit:       limit,
		window:      window,
		maxEntries:  defaultRateLimitMaxEntries,
		entries:     make(map[string]*rateEntry),
		lastCleanup: time.Now(),
	}
}

// Allow consumes one request slot for key and returns whether it is permitted
// along with the remaining wait duration when denied.
func (l *ipRateLimiter) Allow(key string) (bool, time.Duration) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastCleanup) >= time.Minute || len(l.entries) >= l.maxEntries {
		l.pruneLocked(now)
	}

	e, ok := l.entries[key]
	if !ok || !now.Before(e.resetAt) {
		if !ok && len(l.entries) >= l.maxEntries {
			l.evictOldestLocked()
		}
		l.entries[key] = &rateEntry{
			count:   1,
			resetAt: now.Add(l.window),
		}
		return true, 0
	}

	if e.count >= l.limit {
		retry := time.Until(e.resetAt)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}

	e.count++
	return true, 0
}

func (l *ipRateLimiter) pruneLocked(now time.Time) {
	for k, e := range l.entries {
		if !now.Before(e.resetAt) {
			delete(l.entries, k)
		}
	}
	l.lastCleanup = now
}

func (l *ipRateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, e := range l.entries {
		if first || e.resetAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = e.resetAt
			first = false
		}
	}
	if oldestKey != "" {
		delete(l.entries, oldestKey)
	}
}

func (l *ipRateLimiter) wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		allowed, retryAfter := l.Allow(ip)
		if !allowed {
			secs := int(retryAfter.Round(time.Second).Seconds())
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			http.Error(w, "Too many requests. Please try again later.", http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		for _, part := range strings.Split(xff, ",") {
			candidate := strings.TrimSpace(part)
			if parsed := net.ParseIP(candidate); parsed != nil {
				return parsed.String()
			}
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if parsed := net.ParseIP(xri); parsed != nil {
			return parsed.String()
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		if parsed := net.ParseIP(host); parsed != nil {
			return parsed.String()
		}
		if host != "" {
			return host
		}
	}
	if parsed := net.ParseIP(strings.TrimSpace(r.RemoteAddr)); parsed != nil {
		return parsed.String()
	}
	return "unknown"
}
