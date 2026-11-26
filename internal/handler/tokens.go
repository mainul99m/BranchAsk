package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"branchask/internal/db"
	"branchask/internal/mail"
	"branchask/internal/model"
)

type inviteAcceptData struct {
	BaseData
	Token        string
	InviteEmail  string
	InviteName   string
	InvalidToken bool
}

type forgotPasswordData struct {
	BaseData
	Email     string
	Submitted bool
}

type resetPasswordData struct {
	BaseData
	Token        string
	InvalidToken bool
}

func (s *Server) handleInviteAcceptPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawToken := strings.TrimSpace(r.PathValue("token"))
	tok, err := s.DB.GetValidAuthToken(rawToken, model.TokenTypeInvite)
	if err != nil {
		data := inviteAcceptData{
			BaseData:     s.baseData(r, "Accept Invitation"),
			InvalidToken: true,
		}
		data.IsPublic = true
		data.User = nil
		s.render(w, http.StatusBadRequest, "invite_accept.html", data)
		return
	}

	data := inviteAcceptData{
		BaseData:    s.baseData(r, "Accept Invitation"),
		Token:       rawToken,
		InviteEmail: tok.Email,
		InviteName:  tok.Name,
	}
	data.IsPublic = true
	data.User = nil
	s.render(w, http.StatusOK, "invite_accept.html", data)
}

func (s *Server) handleInviteAcceptSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isSameOriginPost(r) {
		http.Error(w, "Forbidden: cross-origin request rejected", http.StatusForbidden)
		return
	}
	rawToken := strings.TrimSpace(r.PathValue("token"))
	tok, err := s.DB.GetValidAuthToken(rawToken, model.TokenTypeInvite)
	if err != nil {
		data := inviteAcceptData{
			BaseData:     s.baseData(r, "Accept Invitation"),
			InvalidToken: true,
		}
		data.IsPublic = true
		data.User = nil
		s.render(w, http.StatusBadRequest, "invite_accept.html", data)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if _, hasName := r.Form["name"]; !hasName {
		name = tok.Name
	}
	password := r.FormValue("password")
	confirm := r.FormValue("confirm_password")

	renderErr := func(msg string, status int, invalid bool) {
		data := inviteAcceptData{
			BaseData:     s.baseData(r, "Accept Invitation"),
			Token:        rawToken,
			InviteEmail:  tok.Email,
			InviteName:   name,
			InvalidToken: invalid,
		}
		data.IsPublic = true
		data.User = nil
		data.FlashError = msg
		s.render(w, status, "invite_accept.html", data)
	}

	if len(password) < minPasswordLen {
		renderErr("Password must be at least 8 characters.", http.StatusUnprocessableEntity, false)
		return
	}
	if len(password) > maxPasswordBytes {
		renderErr("Password must be 72 characters or fewer.", http.StatusUnprocessableEntity, false)
		return
	}
	if password != confirm {
		renderErr("Passwords do not match.", http.StatusUnprocessableEntity, false)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		renderErr("Could not secure password. Please try again.", http.StatusInternalServerError, false)
		return
	}

	user, err := s.DB.AcceptInviteToken(rawToken, name, string(hash))
	if err != nil {
		switch {
		case errors.Is(err, db.ErrInvalidToken):
			renderErr("", http.StatusBadRequest, true)
		case errors.Is(err, db.ErrUserLimitReached):
			renderErr("This workspace has reached its maximum user limit. Contact your administrator.", http.StatusUnprocessableEntity, false)
		case errors.Is(err, db.ErrDuplicateEmail):
			renderErr("An account for this email already exists. Please sign in.", http.StatusUnprocessableEntity, true)
		default:
			renderErr("Could not activate account. Please try again.", http.StatusInternalServerError, false)
		}
		return
	}

	sess, err := s.DB.CreateSession(user.ID)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	setSessionCookie(w, r, sess.Token, sess.ExpiresAt)
	http.Redirect(w, r, "/surveys", http.StatusSeeOther)
}

func (s *Server) handleForgotPasswordPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	settings, _ := s.DB.GetSettings()
	if !settings.IsEmailConfigured() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	data := forgotPasswordData{
		BaseData: s.baseData(r, "Forgot Password"),
	}
	data.IsPublic = true
	s.render(w, http.StatusOK, "forgot_password.html", data)
}

func (s *Server) handleForgotPasswordSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isSameOriginPost(r) {
		http.Error(w, "Forbidden: cross-origin request rejected", http.StatusForbidden)
		return
	}
	settings, _ := s.DB.GetSettings()
	if !settings.IsEmailConfigured() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	email := strings.TrimSpace(r.FormValue("email"))
	if isValidEmail(email) {
		if user, err := s.DB.GetUserByEmail(email); err == nil {
			if rawToken, _, tokErr := s.DB.CreateResetToken(user.ID, user.Email); tokErr == nil {
				resetURL := s.effectiveBaseURL(r, settings) + "/reset-password/" + rawToken
				subject, htmlBody, textBody := mail.BuildPasswordResetEmail(s.Cfg.AppName, s.Cfg.ThemeColor, resetURL)
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				defer cancel()
				if sendErr := s.Mailer.Send(ctx, settings.ResendAPIKey, settings.ResendFromEmail, user.Email, subject, htmlBody, textBody); sendErr != nil {
					log.Printf("password reset email error for %s: %v", user.Email, sendErr)
				}
			}
		}
	}

	// Anti-enumeration: always return an identical HTTP 200 neutral response regardless of email existence.
	data := forgotPasswordData{
		BaseData:  s.baseData(r, "Check Your Email"),
		Submitted: true,
	}
	data.IsPublic = true
	s.render(w, http.StatusOK, "forgot_password.html", data)
}

func (s *Server) handleResetPasswordPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawToken := strings.TrimSpace(r.PathValue("token"))
	if _, err := s.DB.GetValidAuthToken(rawToken, model.TokenTypeReset); err != nil {
		data := resetPasswordData{
			BaseData:     s.baseData(r, "Reset Password"),
			InvalidToken: true,
		}
		data.IsPublic = true
		data.User = nil
		s.render(w, http.StatusBadRequest, "reset_password.html", data)
		return
	}

	data := resetPasswordData{
		BaseData: s.baseData(r, "Reset Password"),
		Token:    rawToken,
	}
	data.IsPublic = true
	data.User = nil
	s.render(w, http.StatusOK, "reset_password.html", data)
}

func (s *Server) handleResetPasswordSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isSameOriginPost(r) {
		http.Error(w, "Forbidden: cross-origin request rejected", http.StatusForbidden)
		return
	}
	rawToken := strings.TrimSpace(r.PathValue("token"))
	if _, err := s.DB.GetValidAuthToken(rawToken, model.TokenTypeReset); err != nil {
		data := resetPasswordData{
			BaseData:     s.baseData(r, "Reset Password"),
			InvalidToken: true,
		}
		data.IsPublic = true
		data.User = nil
		s.render(w, http.StatusBadRequest, "reset_password.html", data)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	password := r.FormValue("password")
	confirm := r.FormValue("confirm_password")

	renderErr := func(msg string, status int, invalid bool) {
		data := resetPasswordData{
			BaseData:     s.baseData(r, "Reset Password"),
			Token:        rawToken,
			InvalidToken: invalid,
		}
		data.IsPublic = true
		data.User = nil
		data.FlashError = msg
		s.render(w, status, "reset_password.html", data)
	}

	if len(password) < minPasswordLen {
		renderErr("Password must be at least 8 characters.", http.StatusUnprocessableEntity, false)
		return
	}
	if len(password) > maxPasswordBytes {
		renderErr("Password must be 72 characters or fewer.", http.StatusUnprocessableEntity, false)
		return
	}
	if password != confirm {
		renderErr("Passwords do not match.", http.StatusUnprocessableEntity, false)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		renderErr("Could not secure password. Please try again.", http.StatusInternalServerError, false)
		return
	}

	if err := s.DB.ConsumeResetTokenAndUpdatePassword(rawToken, string(hash)); err != nil {
		if errors.Is(err, db.ErrInvalidToken) {
			renderErr("", http.StatusBadRequest, true)
			return
		}
		renderErr("Could not update password. Please try again.", http.StatusInternalServerError, false)
		return
	}

	clearSessionCookie(w, r)
	http.Redirect(w, r, "/login?reset=1", http.StatusSeeOther)
}
