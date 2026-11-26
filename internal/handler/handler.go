package handler

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"branchask/internal/config"
	"branchask/internal/db"
	"branchask/internal/mail"
	"branchask/internal/model"
	"branchask/internal/web"
)

const sessionCookieName = "branchask_session"

type contextKey int

const (
	ctxUserKey contextKey = iota
	ctxSessionKey
)

// Server holds shared application dependencies and parsed HTML templates.
type Server struct {
	DB                  *db.Store
	Cfg                 config.Config
	Mailer              *mail.Client
	Templates           map[string]*template.Template
	AssetVersion        string
	loginLimiter        *ipRateLimiter
	forgotLimiter       *ipRateLimiter
	tokenLimiter        *ipRateLimiter
	publicSubmitLimiter *ipRateLimiter
}

// BaseData holds common layout fields injected into every rendered template.
type BaseData struct {
	Title          string
	AppName        string
	ThemeColor     template.CSS
	ThemeColorFG   template.CSS
	ThemeColorText template.CSS
	BrandIconURL   string
	AssetVersion   string
	User           *model.User
	CSRFToken      string
	NavActive      string
	IsPublic       bool
	WideLayout     bool
	FlashError     string
	FlashSuccess   string
}

var pageTemplates = []string{
	"setup.html",
	"login.html",
	"invite_accept.html",
	"forgot_password.html",
	"reset_password.html",
	"dashboard.html",
	"account.html",
	"admin_users.html",
	"admin_settings.html",
	"builder.html",
	"responses.html",
	"public_survey.html",
	"public_thanks.html",
	"public_closed.html",
}

// NewServer parses embedded templates and initializes the HTTP server handler.
func NewServer(store *db.Store, cfg config.Config) (*Server, error) {
	cfg.MaxUsers = config.ClampMaxUsers(cfg.MaxUsers)
	if cfg.ThemeColor == "" {
		cfg.ThemeColor = config.DefaultThemeColor
	}
	if cfg.ThemeColorFG == "" || cfg.ThemeColorText == "" {
		cfg.ThemeColorFG, cfg.ThemeColorText = config.ComputeThemeContrast(cfg.ThemeColor)
	}
	store.SetMaxUsers(cfg.MaxUsers)
	funcMap := template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
		"letter": func(i int) string {
			return string(rune('A' + (i % 26)))
		},
		"fmtTime": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.UTC().Format("2006-01-02 15:04 UTC")
		},
		"timeRemaining": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			d := time.Until(t)
			if d <= 0 {
				return "expired"
			}
			if d >= 48*time.Hour {
				days := int(d.Hours() / 24)
				return fmt.Sprintf("in %d days", days)
			}
			if d >= 2*time.Hour {
				return fmt.Sprintf("in %d hours", int(d.Hours()))
			}
			mins := int(d.Minutes())
			if mins < 1 {
				mins = 1
			}
			return fmt.Sprintf("in %d min", mins)
		},
		"fmtPct": func(p float64) string {
			return fmt.Sprintf("%.1f%%", p)
		},
		"fmtScore": func(v float64) string {
			return fmt.Sprintf("%.2f", v)
		},
		"answerStr": func(answers map[string]string, qID string) string {
			return answers[qID]
		},
		"hasChoice": func(choices map[string]map[string]bool, qID, opt string) bool {
			if m, ok := choices[qID]; ok {
				return m[opt]
			}
			return false
		},
		"fieldErr": func(errs map[string]string, qID string) string {
			return errs[qID]
		},
	}

	templates := make(map[string]*template.Template, len(pageTemplates))
	for _, page := range pageTemplates {
		tmpl, err := template.New("layout.html").Funcs(funcMap).ParseFS(
			web.FS,
			"templates/layout.html",
			"templates/"+page,
		)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", page, err)
		}
		templates[page] = tmpl
	}

	return &Server{
		DB:                  store,
		Cfg:                 cfg,
		Mailer:              mail.NewClient(),
		Templates:           templates,
		AssetVersion:        strconv.FormatInt(time.Now().Unix(), 36),
		loginLimiter:        newIPRateLimiter(10, time.Minute),
		forgotLimiter:       newIPRateLimiter(5, time.Minute),
		tokenLimiter:        newIPRateLimiter(15, time.Minute),
		publicSubmitLimiter: newIPRateLimiter(30, time.Minute),
	}, nil
}

// Routes configures the Go 1.22+ ServeMux with all application routes.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	staticSub, _ := fs.Sub(web.FS, "static")
	staticServer := http.FileServer(http.FS(staticSub))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		staticServer.ServeHTTP(w, r)
	})))

	mux.HandleFunc("GET /brand-icon", s.handleBrandIcon)

	// Setup & authentication
	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupSubmit)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.loginLimiter.wrap(s.handleLoginSubmit))
	mux.HandleFunc("POST /logout", s.requireAuth(s.handleLogout))
	mux.HandleFunc("GET /invite/{token}", s.tokenLimiter.wrap(s.handleInviteAcceptPage))
	mux.HandleFunc("POST /invite/{token}", s.tokenLimiter.wrap(s.handleInviteAcceptSubmit))
	mux.HandleFunc("GET /forgot-password", s.handleForgotPasswordPage)
	mux.HandleFunc("POST /forgot-password", s.forgotLimiter.wrap(s.handleForgotPasswordSubmit))
	mux.HandleFunc("GET /reset-password/{token}", s.tokenLimiter.wrap(s.handleResetPasswordPage))
	mux.HandleFunc("POST /reset-password/{token}", s.tokenLimiter.wrap(s.handleResetPasswordSubmit))

	// Dashboard & Account
	mux.HandleFunc("GET /{$}", s.requireAuth(s.handleDashboard))
	mux.HandleFunc("GET /surveys", s.requireAuth(s.handleDashboard))
	mux.HandleFunc("GET /account", s.requireAuth(s.handleAccountPage))
	mux.HandleFunc("POST /account/profile", s.requireAuth(s.handleAccountProfileUpdate))
	mux.HandleFunc("POST /account/delete", s.requireAuth(s.handleAccountDelete))

	// Admin users, invites & settings
	mux.HandleFunc("GET /admin/settings", s.requireAdmin(s.handleAdminSettingsPage))
	mux.HandleFunc("POST /admin/settings", s.requireAdmin(s.handleAdminSettingsSave))
	mux.HandleFunc("POST /admin/settings/test", s.requireAdmin(s.handleAdminSettingsTestEmail))
	mux.HandleFunc("POST /admin/settings/clear", s.requireAdmin(s.handleAdminSettingsClear))
	mux.HandleFunc("GET /admin/users", s.requireAdmin(s.handleAdminUsers))
	mux.HandleFunc("POST /admin/users/invite", s.requireAdmin(s.handleAdminInviteUser))
	mux.HandleFunc("POST /admin/invites/{id}/regenerate", s.requireAdmin(s.handleAdminRegenerateInvite))
	mux.HandleFunc("POST /admin/invites/{id}/revoke", s.requireAdmin(s.handleAdminRevokeInvite))
	mux.HandleFunc("POST /admin/users/{id}/name", s.requireAdmin(s.handleAdminUpdateUserName))
	mux.HandleFunc("POST /admin/users/{id}/role", s.requireAdmin(s.handleAdminUpdateUserRole))
	mux.HandleFunc("POST /admin/users/{id}/reset-link", s.requireAdmin(s.handleAdminGenerateResetLink))
	mux.HandleFunc("POST /admin/users/{id}/delete", s.requireAdmin(s.handleAdminDeleteUser))

	// Survey builder, sharing & management
	mux.HandleFunc("GET /surveys/new", s.requireAuth(s.handleNewSurveyPage))
	mux.HandleFunc("POST /surveys/new", s.requireAuth(s.handleCreateSurvey))
	mux.HandleFunc("GET /surveys/{id}/edit", s.requireAuth(s.handleEditSurveyPage))
	mux.HandleFunc("POST /surveys/{id}/edit", s.requireAuth(s.handleUpdateSurvey))
	mux.HandleFunc("POST /surveys/{id}/toggle", s.requireAuth(s.handleToggleSurvey))
	mux.HandleFunc("POST /surveys/{id}/delete", s.requireAuth(s.handleDeleteSurvey))
	mux.HandleFunc("POST /surveys/{id}/shares", s.requireAuth(s.handleUpsertSurveyShare))
	mux.HandleFunc("POST /surveys/{id}/shares/{userID}/remove", s.requireAuth(s.handleRemoveSurveyShare))
	mux.HandleFunc("POST /surveys/{id}/owner", s.requireAdmin(s.handleReassignSurveyOwner))

	// Responses & CSV export
	mux.HandleFunc("GET /surveys/{id}/responses", s.requireAuth(s.handleResponses))
	mux.HandleFunc("GET /surveys/{id}/export.csv", s.requireAuth(s.handleExportCSV))

	// Public survey endpoints (no auth)
	mux.HandleFunc("GET /s/{slug}", s.handlePublicSurvey)
	mux.HandleFunc("POST /s/{slug}", s.publicSubmitLimiter.wrap(s.handlePublicSubmit))
	mux.HandleFunc("GET /s/{slug}/thanks", s.handlePublicThanks)

	return s.securityHeaders(mux)
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	imgSrc := "'self' https: data:"
	if strings.HasPrefix(strings.ToLower(s.Cfg.BrandIconURL), "http://") {
		imgSrc += " http:"
	}
	csp := "default-src 'self'; " +
		"script-src 'self' 'unsafe-eval' 'sha256-47Y7xRUIVXITmosjladRK60OPYEE3BWeBiiCmfU0d8s='; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src " + imgSrc + "; " +
		"font-src 'self'; " +
		"connect-src 'self'; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"form-action 'self'; " +
		"frame-ancestors 'none'"

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", csp)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleBrandIcon(w http.ResponseWriter, r *http.Request) {
	if s.Cfg.BrandIconFile == "" {
		http.NotFound(w, r)
		return
	}
	ct, ok := config.BrandIconContentType(s.Cfg.BrandIconFile)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	if ct == "image/svg+xml" {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	}
	http.ServeFile(w, r, s.Cfg.BrandIconFile)
}

func (s *Server) baseData(r *http.Request, title string) BaseData {
	data := BaseData{
		Title:          title,
		AppName:        s.Cfg.AppName,
		ThemeColor:     template.CSS(s.Cfg.ThemeColor),
		ThemeColorFG:   template.CSS(s.Cfg.ThemeColorFG),
		ThemeColorText: template.CSS(s.Cfg.ThemeColorText),
		BrandIconURL:   s.Cfg.BrandIconURL,
		AssetVersion:   s.AssetVersion,
	}
	if u, ok := currentUser(r); ok {
		data.User = &u
	}
	if sess, ok := currentSession(r); ok {
		data.CSRFToken = sess.CSRFToken
	}
	return data
}

func (s *Server) render(w http.ResponseWriter, status int, page string, data any) {
	tmpl, ok := s.Templates[page]
	if !ok {
		log.Printf("missing template: %s", page)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		log.Printf("render %s error: %v", page, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (s *Server) authenticate(r *http.Request) (model.Session, model.User, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return model.Session{}, model.User{}, false
	}
	sess, user, err := s.DB.GetSessionWithUser(c.Value)
	if err != nil {
		return model.Session{}, model.User{}, false
	}
	return sess, user, true
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, user, ok := s.authenticate(r)
		if !ok {
			count, err := s.DB.UserCount()
			if err == nil && count == 0 {
				http.Redirect(w, r, "/setup", http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ctx := context.WithValue(r.Context(), ctxSessionKey, sess)
		ctx = context.WithValue(ctx, ctxUserKey, user)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		user, ok := currentUser(r)
		if !ok || !user.IsAdmin() {
			http.Error(w, "Forbidden: admin access required", http.StatusForbidden)
			return
		}
		next(w, r)
	})
}

func currentUser(r *http.Request) (model.User, bool) {
	u, ok := r.Context().Value(ctxUserKey).(model.User)
	return u, ok
}

func currentSession(r *http.Request) (model.Session, bool) {
	sess, ok := r.Context().Value(ctxSessionKey).(model.Session)
	return sess, ok
}

func requestHost(r *http.Request) string {
	if host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); host != "" {
		return host
	}
	return strings.TrimSpace(r.Host)
}

func isSameOriginPost(r *http.Request) bool {
	expectedHost := requestHost(r)
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		return err == nil && u.Host != "" && strings.EqualFold(u.Host, expectedHost)
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		u, err := url.Parse(referer)
		return err == nil && u.Host != "" && strings.EqualFold(u.Host, expectedHost)
	}
	return true
}

func isRequestHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func verifyCSRF(r *http.Request) bool {
	if !isSameOriginPost(r) {
		return false
	}
	sess, ok := currentSession(r)
	if !ok || sess.CSRFToken == "" {
		return false
	}
	provided := r.FormValue("csrf_token")
	if len(provided) != len(sess.CSRFToken) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(sess.CSRFToken)) == 1
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	isSecure := isRequestHTTPS(r)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecure,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	isSecure := isRequestHTTPS(r)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecure,
	})
}

func parseIDParam(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}

func formatInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func (s *Server) effectiveBaseURL(r *http.Request, settings model.AppSettings) string {
	if base := strings.TrimRight(strings.TrimSpace(settings.AppBaseURL), "/"); base != "" {
		return base
	}
	scheme := "http"
	if isRequestHTTPS(r) {
		scheme = "https"
	}
	host := requestHost(r)
	if host == "" {
		host = "localhost:" + s.Cfg.Port
	}
	return scheme + "://" + strings.TrimRight(host, "/")
}
