package handler

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"branchask/internal/mail"
	"branchask/internal/model"
)

type adminSettingsData struct {
	BaseData
	AppBaseURL      string
	ResendFromEmail string
	MaskedAPIKey    string
	HasAPIKey       bool
	EmailConfigured bool
	AdminEmail      string
}

func (s *Server) handleAdminSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.renderAdminSettings(w, r, http.StatusOK, "", "", nil)
}

func (s *Server) renderAdminSettings(w http.ResponseWriter, r *http.Request, status int, errMsg, successMsg string, override *model.AppSettings) {
	settings, err := s.DB.GetSettings()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if errMsg == "" && successMsg == "" {
		switch {
		case r.URL.Query().Get("saved") == "1":
			successMsg = "Email settings saved."
		case r.URL.Query().Get("cleared") == "1":
			successMsg = "Resend credentials cleared. Email sending is now disabled."
		}
	}

	displaySettings := settings
	if override != nil {
		displaySettings = *override
	}

	appBaseURL := strings.TrimSpace(displaySettings.AppBaseURL)
	if appBaseURL == "" {
		appBaseURL = s.effectiveBaseURL(r, model.AppSettings{})
	}

	me, _ := currentUser(r)
	base := s.baseData(r, "Email Settings")
	base.NavActive = "settings"
	base.FlashError = errMsg
	base.FlashSuccess = successMsg

	data := adminSettingsData{
		BaseData:        base,
		AppBaseURL:      appBaseURL,
		ResendFromEmail: displaySettings.ResendFromEmail,
		MaskedAPIKey:    settings.MaskedAPIKey(),
		HasAPIKey:       settings.HasAPIKey(),
		EmailConfigured: settings.IsEmailConfigured(),
		AdminEmail:      me.Email,
	}
	s.render(w, status, "admin_settings.html", data)
}

func (s *Server) handleAdminSettingsSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	existing, err := s.DB.GetSettings()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	appBaseURL := strings.TrimRight(strings.TrimSpace(r.FormValue("app_base_url")), "/")
	fromEmail := strings.TrimSpace(r.FormValue("resend_from_email"))
	apiKeyInput := strings.TrimSpace(r.FormValue("resend_api_key"))

	next := model.AppSettings{
		AppBaseURL:      appBaseURL,
		ResendFromEmail: fromEmail,
		ResendAPIKey:    existing.ResendAPIKey,
	}
	if apiKeyInput != "" {
		next.ResendAPIKey = apiKeyInput
	}

	if appBaseURL != "" {
		u, parseErr := url.Parse(appBaseURL)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			s.renderAdminSettings(w, r, http.StatusUnprocessableEntity, "App Base URL must start with http:// or https:// and include a valid host.", "", &next)
			return
		}
	}

	if fromEmail != "" && !isValidEmail(fromEmail) {
		s.renderAdminSettings(w, r, http.StatusUnprocessableEntity, "Please enter a valid From Email (e.g. Feedback <noreply@yourdomain.com>).", "", &next)
		return
	}

	if err := s.DB.SaveSettings(next); err != nil {
		s.renderAdminSettings(w, r, http.StatusInternalServerError, "Failed to save settings.", "", &next)
		return
	}

	http.Redirect(w, r, "/admin/settings?saved=1", http.StatusSeeOther)
}

func (s *Server) handleAdminSettingsTestEmail(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	settings, err := s.DB.GetSettings()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !settings.IsEmailConfigured() {
		s.renderAdminSettings(w, r, http.StatusUnprocessableEntity, "Please save both a Resend API key and a From Email address before sending a test email.", "", nil)
		return
	}

	me, _ := currentUser(r)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	subject, htmlBody, textBody := mail.BuildTestEmail(s.Cfg.AppName, s.Cfg.ThemeColor, me.Email)
	if err := s.Mailer.Send(ctx, settings.ResendAPIKey, settings.ResendFromEmail, me.Email, subject, htmlBody, textBody); err != nil {
		s.renderAdminSettings(w, r, http.StatusBadGateway, "Test email failed: "+err.Error(), "", nil)
		return
	}

	s.renderAdminSettings(w, r, http.StatusOK, "", "Test email sent to "+me.Email+".", nil)
}

func (s *Server) handleAdminSettingsClear(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	if err := s.DB.ClearResendSettings(); err != nil {
		s.renderAdminSettings(w, r, http.StatusInternalServerError, "Failed to clear Resend settings.", "", nil)
		return
	}

	http.Redirect(w, r, "/admin/settings?cleared=1", http.StatusSeeOther)
}
