package handler

import (
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"branchask/internal/db"
)

const (
	minPasswordLen   = 8
	maxPasswordBytes = 72
	bcryptCost       = 10
)

var dummyPasswordHash = func() []byte {
	h, _ := bcrypt.GenerateFromPassword([]byte("branchask-dummy-timing-guard"), bcryptCost)
	return h
}()

type authPageData struct {
	BaseData
	Email           string
	Name            string
	EmailConfigured bool
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	count, err := s.DB.UserCount()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if count > 0 {
		if _, _, ok := s.authenticate(r); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	data := authPageData{
		BaseData: s.baseData(r, "Initial Setup"),
	}
	data.IsPublic = true
	s.render(w, http.StatusOK, "setup.html", data)
}

func (s *Server) handleSetupSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isSameOriginPost(r) {
		http.Error(w, "Forbidden: cross-origin request rejected", http.StatusForbidden)
		return
	}
	count, err := s.DB.UserCount()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if count > 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	email := strings.TrimSpace(r.FormValue("email"))
	name := strings.TrimSpace(r.FormValue("name"))
	password := r.FormValue("password")

	renderErr := func(msg string, status int) {
		data := authPageData{
			BaseData: s.baseData(r, "Initial Setup"),
			Email:    email,
			Name:     name,
		}
		data.IsPublic = true
		data.FlashError = msg
		s.render(w, status, "setup.html", data)
	}

	if !isValidEmail(email) {
		renderErr("Please enter a valid email address.", http.StatusUnprocessableEntity)
		return
	}
	if len(password) < minPasswordLen {
		renderErr("Password must be at least 8 characters.", http.StatusUnprocessableEntity)
		return
	}
	if len(password) > maxPasswordBytes {
		renderErr("Password must be 72 characters or fewer.", http.StatusUnprocessableEntity)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		renderErr("Could not secure password. Please try again.", http.StatusInternalServerError)
		return
	}

	user, err := s.DB.CreateFirstAdmin(email, name, string(hash))
	if err != nil {
		if errors.Is(err, db.ErrSetupAlreadyDone) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		renderErr("Could not create admin account.", http.StatusInternalServerError)
		return
	}

	sess, err := s.DB.CreateSession(user.ID)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	setSessionCookie(w, r, sess.Token, sess.ExpiresAt)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	count, err := s.DB.UserCount()
	if err == nil && count == 0 {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if _, _, ok := s.authenticate(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	settings, _ := s.DB.GetSettings()
	data := authPageData{
		BaseData:        s.baseData(r, "Sign In"),
		EmailConfigured: settings.IsEmailConfigured(),
	}
	data.IsPublic = true
	if r.URL.Query().Get("reset") == "1" {
		data.FlashSuccess = "Password updated successfully. Sign in with your new password."
	} else if r.URL.Query().Get("account_deleted") == "1" {
		data.FlashSuccess = "Your account has been deleted."
	}
	s.render(w, http.StatusOK, "login.html", data)
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isSameOriginPost(r) {
		http.Error(w, "Forbidden: cross-origin request rejected", http.StatusForbidden)
		return
	}
	count, err := s.DB.UserCount()
	if err == nil && count == 0 {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission", http.StatusBadRequest)
		return
	}

	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	settings, _ := s.DB.GetSettings()

	renderErr := func(msg string, status int) {
		data := authPageData{
			BaseData:        s.baseData(r, "Sign In"),
			Email:           email,
			EmailConfigured: settings.IsEmailConfigured(),
		}
		data.IsPublic = true
		data.FlashError = msg
		s.render(w, status, "login.html", data)
	}

	if email == "" || password == "" {
		renderErr("Email and password are required.", http.StatusUnprocessableEntity)
		return
	}

	user, err := s.DB.GetUserByEmail(email)
	if err != nil {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
		renderErr("Invalid email or password.", http.StatusUnauthorized)
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		renderErr("Invalid email or password.", http.StatusUnauthorized)
		return
	}

	sess, err := s.DB.CreateSession(user.ID)
	if err != nil {
		renderErr("Could not start session. Please try again.", http.StatusInternalServerError)
		return
	}
	setSessionCookie(w, r, sess.Token, sess.ExpiresAt)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}
	if sess, ok := currentSession(r); ok {
		_ = s.DB.DeleteSession(sess.Token)
	}
	clearSessionCookie(w, r)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func isValidEmail(email string) bool {
	if email == "" || len(email) > 254 {
		return false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil {
		return false
	}
	return strings.Contains(addr.Address, "@")
}
