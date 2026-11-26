package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"branchask/internal/config"
	"branchask/internal/db"
	"branchask/internal/mail"
	"branchask/internal/model"
)

type generatedLinkBanner struct {
	Kind         string
	Title        string
	Email        string
	Role         string
	URL          string
	ExpiresText  string
	CopyLabel    string
	EmailSent    bool
	EmailWarning string
}

type adminDirectoryRow struct {
	Key          string `json:"key"`
	ID           int64  `json:"id"`
	Kind         string `json:"kind"` // "user" or "invite"
	Email        string `json:"email"`
	Name         string `json:"name"`
	DisplayName  string `json:"displayName"`
	HasName      bool   `json:"hasName"`
	Initials     string `json:"initials"`
	Role         string `json:"role"`
	RoleLabel    string `json:"roleLabel"`
	IsSelf       bool   `json:"isSelf"`
	CanDemote    bool   `json:"canDemote"`
	CanDelete    bool   `json:"canDelete"`
	DateText     string `json:"dateText"`
	DateTitle    string `json:"dateTitle"`
	InviteURL    string `json:"inviteUrl,omitempty"`
	NameAction   string `json:"nameAction,omitempty"`
	RoleAction   string `json:"roleAction,omitempty"`
	ResetAction  string `json:"resetAction,omitempty"`
	DeleteAction string `json:"deleteAction,omitempty"`
	RegenAction  string `json:"regenAction,omitempty"`
	RevokeAction string `json:"revokeAction,omitempty"`
}

type adminUsersPayload struct {
	CSRFToken       string              `json:"csrfToken"`
	AtLimit         bool                `json:"atLimit"`
	MaxUsers        int                 `json:"maxUsers"`
	OpenInviteModal bool                `json:"openInviteModal"`
	Rows            []adminDirectoryRow `json:"rows"`
}

type adminUsersData struct {
	BaseData
	Users             []model.User
	PendingInvites    []model.AuthToken
	UnassignedSurveys []model.Survey
	MaxUsers          int
	UsedSlots         int
	ActiveCount       int
	AdminCount        int
	MemberCount       int
	PendingCount      int
	AtLimit           bool
	EmailConfigured   bool
	InviteEmail       string
	InviteName        string
	InviteRole        string
	GeneratedLink     *generatedLinkBanner
	UsersPayloadJSON  string
}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	s.renderAdminUsers(w, r, http.StatusOK, "", "", "", "", model.RoleMember, nil)
}

func (s *Server) renderAdminUsers(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	errMsg, successMsg, inviteEmail, inviteName, inviteRole string,
	banner *generatedLinkBanner,
) {
	users, err := s.DB.ListUsers()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	invites, err := s.DB.ListPendingInvites()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	unassigned, err := s.DB.ListUnassignedSurveys()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	settings, _ := s.DB.GetSettings()

	if errMsg == "" && successMsg == "" {
		switch {
		case r.URL.Query().Get("deleted") == "1":
			successMsg = "User deleted."
		case r.URL.Query().Get("revoked") == "1":
			successMsg = "Invitation revoked."
		case r.URL.Query().Get("name_updated") == "1":
			successMsg = "User name updated."
		case r.URL.Query().Get("role_updated") == "1":
			successMsg = "User role updated."
		case r.URL.Query().Get("reassigned") == "1":
			successMsg = "Survey owner reassigned."
		}
	}

	adminCount := 0
	for _, u := range users {
		if u.IsAdmin() {
			adminCount++
		}
	}

	maxUsers := config.ClampMaxUsers(s.DB.MaxUsers)
	usedSlots := len(users) + len(invites)
	me, _ := currentUser(r)

	base := s.baseData(r, "Manage Users")
	base.NavActive = "users"
	base.FlashError = errMsg
	base.FlashSuccess = successMsg

	rows := make([]adminDirectoryRow, 0, len(users)+len(invites))
	for _, u := range users {
		roleLabel := "Member"
		if u.IsAdmin() {
			roleLabel = "Admin"
		}
		isSelf := u.ID == me.ID
		canDemote := !u.IsAdmin() || adminCount > 1
		canDelete := !isSelf && (!u.IsAdmin() || adminCount > 1)
		trimmedName := strings.TrimSpace(u.Name)
		rows = append(rows, adminDirectoryRow{
			Key:          fmt.Sprintf("user-%d", u.ID),
			ID:           u.ID,
			Kind:         "user",
			Email:        u.Email,
			Name:         trimmedName,
			DisplayName:  u.DisplayName(),
			HasName:      trimmedName != "",
			Initials:     displayInitials(trimmedName, u.Email),
			Role:         u.Role,
			RoleLabel:    roleLabel,
			IsSelf:       isSelf,
			CanDemote:    canDemote,
			CanDelete:    canDelete,
			DateText:     "Joined " + u.CreatedAt.UTC().Format("Jan 2, 2006"),
			DateTitle:    u.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"),
			NameAction:   fmt.Sprintf("/admin/users/%d/name", u.ID),
			RoleAction:   fmt.Sprintf("/admin/users/%d/role", u.ID),
			ResetAction:  fmt.Sprintf("/admin/users/%d/reset-link", u.ID),
			DeleteAction: fmt.Sprintf("/admin/users/%d/delete", u.ID),
		})
	}
	for _, inv := range invites {
		role := model.NormalizeRole(inv.Role)
		roleLabel := "Member"
		if role == model.RoleAdmin {
			roleLabel = "Admin"
		}
		var invURL string
		if banner != nil && banner.Kind == "invite" && strings.EqualFold(banner.Email, inv.Email) {
			invURL = banner.URL
		}
		trimmedName := strings.TrimSpace(inv.Name)
		displayName := trimmedName
		if displayName == "" {
			displayName = inv.Email
		}
		rows = append(rows, adminDirectoryRow{
			Key:          fmt.Sprintf("invite-%d", inv.ID),
			ID:           inv.ID,
			Kind:         "invite",
			Email:        inv.Email,
			Name:         trimmedName,
			DisplayName:  displayName,
			HasName:      trimmedName != "",
			Initials:     displayInitials(trimmedName, inv.Email),
			Role:         role,
			RoleLabel:    roleLabel,
			DateText:     "Expires " + compactExpiresIn(inv.ExpiresAt),
			DateTitle:    inv.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"),
			InviteURL:    invURL,
			RegenAction:  fmt.Sprintf("/admin/invites/%d/regenerate", inv.ID),
			RevokeAction: fmt.Sprintf("/admin/invites/%d/revoke", inv.ID),
		})
	}

	openInviteModal := status == http.StatusUnprocessableEntity && (inviteEmail != "" || inviteName != "")
	payloadBytes, _ := json.Marshal(adminUsersPayload{
		CSRFToken:       base.CSRFToken,
		AtLimit:         usedSlots >= maxUsers,
		MaxUsers:        maxUsers,
		OpenInviteModal: openInviteModal,
		Rows:            rows,
	})

	data := adminUsersData{
		BaseData:          base,
		Users:             users,
		PendingInvites:    invites,
		UnassignedSurveys: unassigned,
		MaxUsers:          maxUsers,
		UsedSlots:         usedSlots,
		ActiveCount:       len(users),
		AdminCount:        adminCount,
		MemberCount:       len(users) - adminCount,
		PendingCount:      len(invites),
		AtLimit:           usedSlots >= maxUsers,
		EmailConfigured:   settings.IsEmailConfigured(),
		InviteEmail:       inviteEmail,
		InviteName:        inviteName,
		InviteRole:        model.NormalizeRole(inviteRole),
		GeneratedLink:     banner,
		UsersPayloadJSON:  string(payloadBytes),
	}
	s.render(w, status, "admin_users.html", data)
}

func displayInitials(name, email string) string {
	fields := strings.Fields(strings.TrimSpace(name))
	if len(fields) >= 2 {
		first := firstAlphaNumRune(fields[0])
		last := firstAlphaNumRune(fields[len(fields)-1])
		if first != 0 && last != 0 {
			return strings.ToUpper(string([]rune{first, last}))
		}
	}
	if len(fields) == 1 {
		var letters []rune
		for _, r := range strings.ToUpper(fields[0]) {
			if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				letters = append(letters, r)
				if len(letters) == 2 {
					break
				}
			}
		}
		if len(letters) > 0 {
			return string(letters)
		}
	}
	return emailInitials(email)
}

func firstAlphaNumRune(word string) rune {
	for _, r := range strings.ToUpper(word) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
	}
	return 0
}

func emailInitials(email string) string {
	local, _, _ := strings.Cut(strings.TrimSpace(email), "@")
	if local == "" {
		return "?"
	}
	var letters []rune
	for _, r := range strings.ToUpper(local) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			letters = append(letters, r)
			if len(letters) == 2 {
				break
			}
		}
	}
	if len(letters) == 0 {
		return "U"
	}
	return string(letters)
}

func compactExpiresIn(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Until(t)
	if d <= 0 {
		return "expired"
	}
	if d >= 24*time.Hour {
		days := int(d.Hours() / 24)
		return fmt.Sprintf("in %dd", days)
	}
	if d >= time.Hour {
		return fmt.Sprintf("in %dh", int(d.Hours()))
	}
	mins := int(d.Minutes())
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf("in %dm", mins)
}

func (s *Server) handleAdminInviteUser(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	name := strings.TrimSpace(r.FormValue("name"))
	role := model.NormalizeRole(r.FormValue("role"))
	if !isValidEmail(email) {
		s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, "Please enter a valid email address.", "", email, name, role, nil)
		return
	}

	s.issueAndRenderInvite(w, r, email, name, role)
}

func (s *Server) handleAdminRegenerateInvite(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	inv, err := s.DB.GetPendingInviteByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			s.renderAdminUsers(w, r, http.StatusNotFound, "Invitation is no longer active or has expired.", "", "", "", model.RoleMember, nil)
			return
		}
		s.renderAdminUsers(w, r, http.StatusInternalServerError, "Database error loading invitation.", "", "", "", model.RoleMember, nil)
		return
	}

	s.issueAndRenderInvite(w, r, inv.Email, inv.Name, inv.Role)
}

func (s *Server) issueAndRenderInvite(w http.ResponseWriter, r *http.Request, email, name, role string) {
	role = model.NormalizeRole(role)
	rawToken, _, err := s.DB.CreateInviteToken(email, name, role)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrUserLimitReached):
			msg := fmt.Sprintf("Maximum limit of %d users (including pending invites) reached.", config.ClampMaxUsers(s.DB.MaxUsers))
			s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, msg, "", email, name, role, nil)
		case errors.Is(err, db.ErrDuplicateEmail):
			s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, "A user with that email already exists.", "", email, name, role, nil)
		default:
			s.renderAdminUsers(w, r, http.StatusInternalServerError, "Could not create invitation.", "", email, name, role, nil)
		}
		return
	}

	settings, _ := s.DB.GetSettings()
	baseURL := s.effectiveBaseURL(r, settings)
	inviteURL := baseURL + "/invite/" + rawToken

	banner := &generatedLinkBanner{
		Kind:        "invite",
		Title:       "Magic invite link ready",
		Email:       email,
		Role:        role,
		URL:         inviteURL,
		ExpiresText: "Expires in 7 days • Single-use",
		CopyLabel:   "Copy Invite Link",
	}

	var successMsg string
	if settings.IsEmailConfigured() {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		subject, htmlBody, textBody := mail.BuildInviteEmail(s.Cfg.AppName, s.Cfg.ThemeColor, inviteURL)
		if sendErr := s.Mailer.Send(ctx, settings.ResendAPIKey, settings.ResendFromEmail, email, subject, htmlBody, textBody); sendErr != nil {
			banner.EmailWarning = "Link created, but sending via Resend failed: " + sendErr.Error()
		} else {
			banner.EmailSent = true
			successMsg = "Invitation email sent to " + email + "."
		}
	}

	s.renderAdminUsers(w, r, http.StatusOK, "", successMsg, "", "", model.RoleMember, banner)
}

func (s *Server) handleAdminRevokeInvite(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if err := s.DB.RevokeInviteToken(id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			s.renderAdminUsers(w, r, http.StatusNotFound, "Invitation not found or already revoked.", "", "", "", model.RoleMember, nil)
			return
		}
		s.renderAdminUsers(w, r, http.StatusInternalServerError, "Failed to revoke invitation.", "", "", "", model.RoleMember, nil)
		return
	}

	http.Redirect(w, r, "/admin/users?revoked=1", http.StatusSeeOther)
}

func (s *Server) handleAdminUpdateUserName(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	targetID, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if err := s.DB.UpdateUserName(targetID, name); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderAdminUsers(w, r, http.StatusInternalServerError, "Failed to update user name.", "", "", "", model.RoleMember, nil)
		return
	}

	http.Redirect(w, r, "/admin/users?name_updated=1", http.StatusSeeOther)
}

func (s *Server) handleAdminUpdateUserRole(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	targetID, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	role := strings.TrimSpace(r.FormValue("role"))
	if role != model.RoleAdmin && role != model.RoleMember {
		s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, "Invalid role specified.", "", "", "", model.RoleMember, nil)
		return
	}

	if err := s.DB.UpdateUserRole(targetID, role); err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, db.ErrLastAdmin):
			s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, "Cannot demote the last remaining admin. Promote another user to admin first.", "", "", "", model.RoleMember, nil)
		default:
			s.renderAdminUsers(w, r, http.StatusInternalServerError, "Failed to update user role.", "", "", "", model.RoleMember, nil)
		}
		return
	}

	http.Redirect(w, r, "/admin/users?role_updated=1", http.StatusSeeOther)
}

func (s *Server) handleAdminGenerateResetLink(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	targetID, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	target, err := s.DB.GetUserByID(targetID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.renderAdminUsers(w, r, http.StatusInternalServerError, "Failed to look up user.", "", "", "", model.RoleMember, nil)
		return
	}

	rawToken, _, err := s.DB.CreateResetToken(target.ID, target.Email)
	if err != nil {
		s.renderAdminUsers(w, r, http.StatusInternalServerError, "Failed to generate password reset link.", "", "", "", model.RoleMember, nil)
		return
	}

	settings, _ := s.DB.GetSettings()
	baseURL := s.effectiveBaseURL(r, settings)
	resetURL := baseURL + "/reset-password/" + rawToken

	banner := &generatedLinkBanner{
		Kind:        "reset",
		Title:       "Password reset link generated",
		Email:       target.Email,
		URL:         resetURL,
		ExpiresText: "Expires in 1 hour • Single-use",
		CopyLabel:   "Copy Reset Link",
	}
	s.renderAdminUsers(w, r, http.StatusOK, "", "", "", "", model.RoleMember, banner)
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	targetID, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	me, _ := currentUser(r)
	if me.ID == targetID {
		s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, "To delete your own account, use the Account page.", "", "", "", model.RoleMember, nil)
		return
	}

	if err := s.DB.DeleteUser(targetID); err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, db.ErrLastAdmin):
			s.renderAdminUsers(w, r, http.StatusUnprocessableEntity, "Cannot delete the last remaining admin.", "", "", "", model.RoleMember, nil)
		default:
			s.renderAdminUsers(w, r, http.StatusInternalServerError, "Failed to delete user.", "", "", "", model.RoleMember, nil)
		}
		return
	}

	http.Redirect(w, r, "/admin/users?deleted=1", http.StatusSeeOther)
}
