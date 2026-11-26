package handler

import (
	"errors"
	"net/http"
	"strings"

	"branchask/internal/db"
	"branchask/internal/model"
)

type accountPageData struct {
	BaseData
	OwnedSurveys []model.Survey
	AdminCount   int
	IsLastAdmin  bool
}

func (s *Server) handleAccountPage(w http.ResponseWriter, r *http.Request) {
	s.renderAccountPage(w, r, http.StatusOK, "")
}

func (s *Server) renderAccountPage(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	me, _ := currentUser(r)
	owned, err := s.DB.ListOwnedSurveys(me.ID)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	adminCount, err := s.DB.AdminCount()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	base := s.baseData(r, "Account")
	base.NavActive = "account"
	base.FlashError = errMsg
	if errMsg == "" && r.URL.Query().Get("profile_saved") == "1" {
		base.FlashSuccess = "Display name updated."
	}

	s.render(w, status, "account.html", accountPageData{
		BaseData:     base,
		OwnedSurveys: owned,
		AdminCount:   adminCount,
		IsLastAdmin:  me.IsAdmin() && adminCount <= 1,
	})
}

func (s *Server) handleAccountProfileUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	me, _ := currentUser(r)
	name := strings.TrimSpace(r.FormValue("name"))
	if err := s.DB.UpdateUserName(me.ID, name); err != nil {
		s.renderAccountPage(w, r, http.StatusInternalServerError, "Could not update display name. Please try again.")
		return
	}

	http.Redirect(w, r, "/account?profile_saved=1", http.StatusSeeOther)
}

func (s *Server) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	me, _ := currentUser(r)
	adminCount, err := s.DB.AdminCount()
	if err != nil {
		s.renderAccountPage(w, r, http.StatusInternalServerError, "Database error.")
		return
	}
	if me.IsAdmin() && adminCount <= 1 {
		s.renderAccountPage(w, r, http.StatusUnprocessableEntity, "You are the only admin. Promote another user to admin before deleting your account.")
		return
	}

	if r.FormValue("confirm_delete") != "1" {
		s.renderAccountPage(w, r, http.StatusUnprocessableEntity, "Please confirm that you want to permanently delete your account.")
		return
	}

	owned, err := s.DB.ListOwnedSurveys(me.ID)
	if err != nil {
		s.renderAccountPage(w, r, http.StatusInternalServerError, "Database error loading owned surveys.")
		return
	}

	var deleteIDs []int64
	for _, sv := range owned {
		key := "survey_action_" + formatInt64(sv.ID)
		if r.FormValue(key) == "delete" {
			deleteIDs = append(deleteIDs, sv.ID)
		}
	}

	if err := s.DB.DeleteAccountWithDispositions(me.ID, deleteIDs); err != nil {
		if errors.Is(err, db.ErrLastAdmin) {
			s.renderAccountPage(w, r, http.StatusUnprocessableEntity, "You are the only admin. Promote another user to admin before deleting your account.")
			return
		}
		s.renderAccountPage(w, r, http.StatusInternalServerError, "Could not delete account. Please try again.")
		return
	}

	clearSessionCookie(w, r)
	http.Redirect(w, r, "/login?account_deleted=1", http.StatusSeeOther)
}
