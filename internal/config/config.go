package config

import (
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultPort       = "8080"
	DefaultDBPath     = "/data/app.db"
	DefaultAppName    = "BranchAsk"
	DefaultThemeColor = "#2563eb"
	DefaultMaxUsers   = 10
	MinMaxUsers       = 1
	MaxMaxUsers       = 100
)

var (
	hexColorRe   = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	namedColorRe = regexp.MustCompile(`^[a-zA-Z]{3,20}$`)
)

// Config holds runtime configuration loaded from environment variables.
type Config struct {
	Port           string
	DBPath         string
	AppName        string
	ThemeColor     string
	ThemeColorFG   string
	ThemeColorText string
	BrandIconURL   string
	BrandIconFile  string
	MaxUsers       int
}

// Load reads optional environment variables and applies safe defaults.
func Load() Config {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = DefaultPort
	}

	dbPath := strings.TrimSpace(os.Getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = DefaultDBPath
	}

	appName := strings.TrimSpace(os.Getenv("APP_NAME"))
	if appName == "" {
		appName = DefaultAppName
	}

	themeColor := strings.TrimSpace(os.Getenv("THEME_COLOR"))
	if themeColor == "" {
		themeColor = DefaultThemeColor
	} else if !isValidCSSColor(themeColor) {
		log.Printf("warning: invalid THEME_COLOR %q, falling back to %s", themeColor, DefaultThemeColor)
		themeColor = DefaultThemeColor
	}

	iconURL, iconFile := resolveBrandIcon(strings.TrimSpace(os.Getenv("BRAND_ICON")))
	maxUsers := ParseMaxUsers(os.Getenv("MAX_USERS"))
	themeFG, themeText := ComputeThemeContrast(themeColor)

	return Config{
		Port:           port,
		DBPath:         dbPath,
		AppName:        appName,
		ThemeColor:     themeColor,
		ThemeColorFG:   themeFG,
		ThemeColorText: themeText,
		BrandIconURL:   iconURL,
		BrandIconFile:  iconFile,
		MaxUsers:       maxUsers,
	}
}

// ComputeThemeContrast returns accessible foreground text colors for filled `--primary` surfaces
// (`fg`, either "#0f172a" or "#ffffff") and for `--primary`-tinted text on light backgrounds (`textCSS`).
func ComputeThemeContrast(cssColor string) (fg string, textCSS string) {
	r, g, b, ok := parseHexColor(strings.TrimSpace(cssColor))
	if !ok {
		switch strings.ToLower(strings.TrimSpace(cssColor)) {
		case "white", "yellow", "lime", "cyan", "aqua", "silver", "gold", "pink", "coral", "khaki", "beige", "ivory", "wheat", "lavender", "bisque", "orange", "turquoise", "aquamarine", "chartreuse", "springgreen", "greenyellow":
			return "#0f172a", "color-mix(in srgb, var(--primary) 42%, #0f172a)"
		default:
			return "#ffffff", "color-mix(in srgb, var(--primary) 82%, black)"
		}
	}

	lum := relativeLuminance(r, g, b)
	// WCAG contrast ratio against white (L=1.0) vs dark slate #0f172a (L≈0.0085)
	const darkLum = 0.0085
	contrastWhite := (1.0 + 0.05) / (lum + 0.05)
	contrastDark := (lum + 0.05) / (darkLum + 0.05)
	if contrastDark >= contrastWhite {
		return "#0f172a", "color-mix(in srgb, var(--primary) 42%, #0f172a)"
	}
	return "#ffffff", "color-mix(in srgb, var(--primary) 82%, black)"
}

func parseHexColor(s string) (r, g, b float64, ok bool) {
	if !strings.HasPrefix(s, "#") {
		return 0, 0, 0, false
	}
	hex := s[1:]
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		return 0, 0, 0, false
	}
	rv, err1 := strconv.ParseUint(hex[0:2], 16, 8)
	gv, err2 := strconv.ParseUint(hex[2:4], 16, 8)
	bv, err3 := strconv.ParseUint(hex[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, false
	}
	return float64(rv) / 255.0, float64(gv) / 255.0, float64(bv) / 255.0, true
}

func relativeLuminance(r, g, b float64) float64 {
	lin := func(c float64) float64 {
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}

// ParseMaxUsers parses MAX_USERS from environment, defaulting to 10 on empty/invalid
// and clamping valid integers to the [1, 100] range.
func ParseMaxUsers(raw string) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultMaxUsers
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		log.Printf("warning: invalid MAX_USERS %q, defaulting to %d", raw, DefaultMaxUsers)
		return DefaultMaxUsers
	}
	if n < MinMaxUsers {
		log.Printf("warning: MAX_USERS %d below minimum, clamping to %d", n, MinMaxUsers)
		return MinMaxUsers
	}
	if n > MaxMaxUsers {
		log.Printf("warning: MAX_USERS %d above maximum, clamping to %d", n, MaxMaxUsers)
		return MaxMaxUsers
	}
	return n
}

// ClampMaxUsers normalizes an integer user limit into [1, 100], defaulting 0 to 10.
func ClampMaxUsers(n int) int {
	if n == 0 {
		return DefaultMaxUsers
	}
	if n < MinMaxUsers {
		return MinMaxUsers
	}
	if n > MaxMaxUsers {
		return MaxMaxUsers
	}
	return n
}

func isValidCSSColor(v string) bool {
	return hexColorRe.MatchString(v) || namedColorRe.MatchString(v)
}

// BrandIconContentType returns the allowed MIME content type for a local brand icon path.
func BrandIconContentType(filePath string) (string, bool) {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filePath))) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".svg":
		return "image/svg+xml", true
	case ".webp":
		return "image/webp", true
	case ".ico":
		return "image/x-icon", true
	case ".gif":
		return "image/gif", true
	default:
		return "", false
	}
}

func resolveBrandIcon(raw string) (iconURL string, iconFile string) {
	if raw == "" {
		return "", ""
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if strings.ContainsAny(raw, " \t\r\n") {
			log.Printf("warning: invalid BRAND_ICON URL %q, ignoring", raw)
			return "", ""
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			log.Printf("warning: invalid BRAND_ICON URL %q, ignoring", raw)
			return "", ""
		}
		return u.String(), ""
	}

	if _, ok := BrandIconContentType(raw); !ok {
		log.Printf("warning: BRAND_ICON file %q has unsupported image extension, ignoring", raw)
		return "", ""
	}
	info, err := os.Stat(raw)
	if err != nil || info.IsDir() {
		log.Printf("warning: BRAND_ICON file %q not found or unreadable, ignoring", raw)
		return "", ""
	}
	return "/brand-icon", raw
}
