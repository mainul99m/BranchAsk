package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"branchask/internal/db"
	"branchask/internal/model"
)

type dashboardSurveyItem struct {
	model.Survey
	AccessBadge      string
	AccessBadgeClass string
	IsShared         bool
	CanEdit          bool
	CanToggle        bool
	CanDelete        bool
}

type ownerSurveyGroup struct {
	OwnerDisplayName string
	OwnerEmail       string
	Surveys          []dashboardSurveyItem
}

type dashboardData struct {
	BaseData
	Tab             string // "mine" or "others"
	MyCount         int
	OthersCount     int
	Surveys         []dashboardSurveyItem
	UnassignedGroup []dashboardSurveyItem
	OwnerGroups     []ownerSurveyGroup
	AllUsers        []model.User
}

type builderData struct {
	BaseData
	IsEdit           bool
	SurveyID         int64
	Slug             string
	SurveyTitle      string
	Description      string
	IsActive         bool
	PayloadJSON      string
	CanManageShares  bool
	CanReassignOwner bool
	HasOwner         bool
	OwnerID          int64
	OwnerEmail       string
	OwnerDisplayName string
	Shares           []model.SurveyShare
	ShareableUsers   []model.User
	AllUsers         []model.User
}

type builderPayload struct {
	Title       string          `json:"title"`
	Description string          `json:"description"`
	IsActive    bool            `json:"isActive"`
	Sections    []model.Section `json:"sections"`
}

func makeBuilderPayload(title, desc string, active bool, sections []model.Section) string {
	if sections == nil {
		sections = []model.Section{}
	}
	b, _ := json.Marshal(builderPayload{
		Title:       title,
		Description: desc,
		IsActive:    active,
		Sections:    sections,
	})
	return string(b)
}

func toDashboardItem(sv model.Survey, viewer model.User, adminOtherView bool) dashboardSurveyItem {
	item := dashboardSurveyItem{Survey: sv}
	if adminOtherView {
		item.CanEdit = true
		item.CanToggle = true
		item.CanDelete = true
		return item
	}

	if sv.OwnerID.Valid && sv.OwnerID.Int64 == viewer.ID {
		item.AccessBadge = "Owned"
		item.AccessBadgeClass = "badge-owned"
		item.CanEdit = true
		item.CanToggle = true
		item.CanDelete = true
		return item
	}

	item.IsShared = true
	switch sv.SharePermission {
	case model.PermCoEditor:
		item.AccessBadge = "Shared: Co-Editor"
		item.AccessBadgeClass = "badge-shared-edit"
		item.CanEdit = true
		item.CanToggle = true
	default:
		item.AccessBadge = "Shared: View Responses"
		item.AccessBadgeClass = "badge-shared-view"
	}
	return item
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	me, _ := currentUser(r)

	tab := "mine"
	if me.IsAdmin() && r.URL.Query().Get("tab") == "others" {
		tab = "others"
	}

	mySurveys, err := s.DB.ListMySurveys(me.ID)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	var otherSurveys []model.Survey
	if me.IsAdmin() {
		otherSurveys, err = s.DB.ListOtherUsersSurveys(me.ID)
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
	}

	base := s.baseData(r, "Surveys")
	base.NavActive = "surveys"
	switch {
	case r.URL.Query().Get("deleted") == "1":
		base.FlashSuccess = "Survey deleted."
	case r.URL.Query().Get("reassigned") == "1":
		base.FlashSuccess = "Survey owner updated."
	}

	data := dashboardData{
		BaseData:    base,
		Tab:         tab,
		MyCount:     len(mySurveys),
		OthersCount: len(otherSurveys),
	}

	if tab == "others" && me.IsAdmin() {
		allUsers, err := s.DB.ListUsers()
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
		data.AllUsers = allUsers

		groupMap := make(map[int64]*ownerSurveyGroup)
		for _, sv := range otherSurveys {
			item := toDashboardItem(sv, me, true)
			if !sv.OwnerID.Valid || strings.TrimSpace(sv.OwnerEmail) == "" {
				data.UnassignedGroup = append(data.UnassignedGroup, item)
				continue
			}
			grp, ok := groupMap[sv.OwnerID.Int64]
			if !ok {
				grp = &ownerSurveyGroup{
					OwnerDisplayName: sv.OwnerDisplayName(),
					OwnerEmail:       sv.OwnerEmail,
				}
				groupMap[sv.OwnerID.Int64] = grp
			}
			grp.Surveys = append(grp.Surveys, item)
		}

		groups := make([]ownerSurveyGroup, 0, len(groupMap))
		for _, grp := range groupMap {
			sort.Slice(grp.Surveys, func(i, j int) bool {
				li, lj := strings.ToLower(grp.Surveys[i].Title), strings.ToLower(grp.Surveys[j].Title)
				if li == lj {
					return grp.Surveys[i].ID > grp.Surveys[j].ID
				}
				return li < lj
			})
			groups = append(groups, *grp)
		}
		sort.Slice(groups, func(i, j int) bool {
			ni, nj := strings.ToLower(groups[i].OwnerDisplayName), strings.ToLower(groups[j].OwnerDisplayName)
			if ni == nj {
				return strings.ToLower(groups[i].OwnerEmail) < strings.ToLower(groups[j].OwnerEmail)
			}
			return ni < nj
		})
		data.OwnerGroups = groups
	} else {
		items := make([]dashboardSurveyItem, 0, len(mySurveys))
		for _, sv := range mySurveys {
			items = append(items, toDashboardItem(sv, me, false))
		}
		data.Surveys = items
	}

	s.render(w, http.StatusOK, "dashboard.html", data)
}

func (s *Server) handleNewSurveyPage(w http.ResponseWriter, r *http.Request) {
	base := s.baseData(r, "New Survey")
	base.NavActive = "new"
	base.WideLayout = true

	defaultSections := []model.Section{
		{
			ID:    "",
			Title: "General",
			Questions: []model.Question{
				{ID: "", Type: model.TypeShortText, Label: "What is your name?", Required: false},
			},
		},
	}
	s.render(w, http.StatusOK, "builder.html", builderData{
		BaseData:    base,
		IsEdit:      false,
		IsActive:    true,
		PayloadJSON: makeBuilderPayload("", "", true, defaultSections),
	})
}

func (s *Server) handleCreateSurvey(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	title := strings.TrimSpace(r.FormValue("title"))
	description := strings.TrimSpace(r.FormValue("description"))
	isActive := r.FormValue("is_active") == "1" || r.FormValue("is_active") == "on"
	rawSchema := r.FormValue("schema_json")

	renderErr := func(msg string) {
		base := s.baseData(r, "New Survey")
		base.NavActive = "new"
		base.WideLayout = true
		base.FlashError = msg
		var parsed []model.Section
		_ = json.Unmarshal([]byte(rawSchema), &parsed)
		s.render(w, http.StatusUnprocessableEntity, "builder.html", builderData{
			BaseData:    base,
			IsEdit:      false,
			SurveyTitle: title,
			Description: description,
			IsActive:    isActive,
			PayloadJSON: makeBuilderPayload(title, description, isActive, parsed),
		})
	}

	if title == "" {
		renderErr("Survey title is required.")
		return
	}
	if utf8.RuneCountInString(title) > 300 {
		renderErr("Survey title must be 300 characters or fewer.")
		return
	}
	if utf8.RuneCountInString(description) > 2000 {
		renderErr("Survey description must be 2,000 characters or fewer.")
		return
	}

	_, normalizedJSON, err := model.ValidateAndNormalizeSections(rawSchema)
	if err != nil {
		renderErr(err.Error())
		return
	}

	user, _ := currentUser(r)
	sv, err := s.DB.CreateSurvey(title, description, isActive, normalizedJSON, user.ID)
	if err != nil {
		renderErr("Could not save survey. Please try again.")
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/surveys/%d/edit?saved=1", sv.ID), http.StatusSeeOther)
}

func (s *Server) populateBuilderShareData(me model.User, sv model.Survey, access model.SurveyAccess, data *builderData) error {
	data.HasOwner = sv.OwnerID.Valid
	if sv.OwnerID.Valid {
		data.OwnerID = sv.OwnerID.Int64
	}
	data.OwnerEmail = sv.OwnerEmail
	data.OwnerDisplayName = sv.OwnerDisplayName()
	data.CanManageShares = access.CanManageShares()
	data.CanReassignOwner = me.IsAdmin()

	if !data.CanManageShares && !data.CanReassignOwner {
		return nil
	}

	shares, err := s.DB.ListSurveyShares(sv.ID)
	if err != nil {
		return err
	}
	data.Shares = shares

	allUsers, err := s.DB.ListUsers()
	if err != nil {
		return err
	}
	sort.Slice(allUsers, func(i, j int) bool {
		ni, nj := strings.ToLower(allUsers[i].DisplayName()), strings.ToLower(allUsers[j].DisplayName())
		if ni == nj {
			return strings.ToLower(allUsers[i].Email) < strings.ToLower(allUsers[j].Email)
		}
		return ni < nj
	})
	data.AllUsers = allUsers

	var shareable []model.User
	for _, u := range allUsers {
		if sv.OwnerID.Valid && u.ID == sv.OwnerID.Int64 {
			continue
		}
		shareable = append(shareable, u)
	}
	data.ShareableUsers = shareable
	return nil
}

func (s *Server) handleEditSurveyPage(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	sv, err := s.DB.GetSurveyByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	me, _ := currentUser(r)
	access, err := s.resolveSurveyAccess(me, sv)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !access.CanEdit() {
		http.Error(w, "Forbidden: you do not have permission to edit this survey", http.StatusForbidden)
		return
	}

	base := s.baseData(r, "Edit: "+sv.Title)
	base.NavActive = "surveys"
	base.WideLayout = true
	switch {
	case r.URL.Query().Get("saved") == "1":
		base.FlashSuccess = "Survey saved."
	case r.URL.Query().Get("shared") == "1":
		base.FlashSuccess = "Collaborator access updated."
	case r.URL.Query().Get("unshared") == "1":
		base.FlashSuccess = "Collaborator removed."
	case r.URL.Query().Get("reassigned") == "1":
		base.FlashSuccess = "Survey owner updated."
	}

	data := builderData{
		BaseData:    base,
		IsEdit:      true,
		SurveyID:    sv.ID,
		Slug:        sv.Slug,
		SurveyTitle: sv.Title,
		Description: sv.Description,
		IsActive:    sv.IsActive,
		PayloadJSON: makeBuilderPayload(sv.Title, sv.Description, sv.IsActive, sv.Sections),
	}
	if err := s.populateBuilderShareData(me, sv, access, &data); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	s.render(w, http.StatusOK, "builder.html", data)
}

func (s *Server) handleUpdateSurvey(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	existing, err := s.DB.GetSurveyByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	me, _ := currentUser(r)
	access, err := s.resolveSurveyAccess(me, existing)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !access.CanEdit() {
		http.Error(w, "Forbidden: you do not have permission to edit this survey", http.StatusForbidden)
		return
	}

	title := strings.TrimSpace(r.FormValue("title"))
	description := strings.TrimSpace(r.FormValue("description"))
	isActive := r.FormValue("is_active") == "1" || r.FormValue("is_active") == "on"
	rawSchema := r.FormValue("schema_json")

	renderErr := func(msg string) {
		base := s.baseData(r, "Edit: "+existing.Title)
		base.NavActive = "surveys"
		base.WideLayout = true
		base.FlashError = msg
		var parsed []model.Section
		if err := json.Unmarshal([]byte(rawSchema), &parsed); err != nil {
			parsed = existing.Sections
		}
		data := builderData{
			BaseData:    base,
			IsEdit:      true,
			SurveyID:    existing.ID,
			Slug:        existing.Slug,
			SurveyTitle: title,
			Description: description,
			IsActive:    isActive,
			PayloadJSON: makeBuilderPayload(title, description, isActive, parsed),
		}
		_ = s.populateBuilderShareData(me, existing, access, &data)
		s.render(w, http.StatusUnprocessableEntity, "builder.html", data)
	}

	if title == "" {
		renderErr("Survey title is required.")
		return
	}
	if utf8.RuneCountInString(title) > 300 {
		renderErr("Survey title must be 300 characters or fewer.")
		return
	}
	if utf8.RuneCountInString(description) > 2000 {
		renderErr("Survey description must be 2,000 characters or fewer.")
		return
	}

	_, normalizedJSON, err := model.ValidateAndNormalizeSections(rawSchema)
	if err != nil {
		renderErr(err.Error())
		return
	}

	if err := s.DB.UpdateSurvey(id, title, description, isActive, normalizedJSON); err != nil {
		renderErr("Could not update survey.")
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/surveys/%d/edit?saved=1", id), http.StatusSeeOther)
}

func (s *Server) handleToggleSurvey(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	sv, err := s.DB.GetSurveyByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	me, _ := currentUser(r)
	access, err := s.resolveSurveyAccess(me, sv)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !access.CanToggle() {
		http.Error(w, "Forbidden: you do not have permission to change this survey's status", http.StatusForbidden)
		return
	}

	if err := s.DB.ToggleSurveyActive(id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	target := "/"
	if me.IsAdmin() && r.FormValue("return_to") == "others" {
		target = "/surveys?tab=others"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleDeleteSurvey(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	sv, err := s.DB.GetSurveyByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	me, _ := currentUser(r)
	access, err := s.resolveSurveyAccess(me, sv)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !access.CanDelete() {
		http.Error(w, "Forbidden: only the survey owner or an admin can delete this survey", http.StatusForbidden)
		return
	}

	if err := s.DB.DeleteSurvey(id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	target := "/?deleted=1"
	if me.IsAdmin() && r.FormValue("return_to") == "others" {
		target = "/surveys?tab=others&deleted=1"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleUpsertSurveyShare(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	sv, err := s.DB.GetSurveyByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	me, _ := currentUser(r)
	access, err := s.resolveSurveyAccess(me, sv)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !access.CanManageShares() {
		http.Error(w, "Forbidden: only the survey owner or an admin can manage sharing", http.StatusForbidden)
		return
	}

	targetUserID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("user_id")), 10, 64)
	if err != nil || targetUserID <= 0 {
		http.Error(w, "Invalid user selection", http.StatusUnprocessableEntity)
		return
	}
	perm := strings.TrimSpace(r.FormValue("permission"))
	if perm != model.PermResponsesOnly && perm != model.PermCoEditor {
		http.Error(w, "Invalid permission level", http.StatusUnprocessableEntity)
		return
	}

	if err := s.DB.UpsertSurveyShare(sv.ID, targetUserID, perm); err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			http.NotFound(w, r)
		case errors.Is(err, db.ErrCannotShareOwner):
			http.Error(w, "Cannot share a survey with its own owner", http.StatusUnprocessableEntity)
		default:
			http.Error(w, "Failed to update survey share", http.StatusInternalServerError)
		}
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/surveys/%d/edit?shared=1#sharing", sv.ID), http.StatusSeeOther)
}

func (s *Server) handleRemoveSurveyShare(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	targetUserID, err := parseIDParam(r, "userID")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	sv, err := s.DB.GetSurveyByID(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	me, _ := currentUser(r)
	access, err := s.resolveSurveyAccess(me, sv)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if !access.CanManageShares() {
		http.Error(w, "Forbidden: only the survey owner or an admin can manage sharing", http.StatusForbidden)
		return
	}

	if err := s.DB.RemoveSurveyShare(sv.ID, targetUserID); err != nil && !errors.Is(err, db.ErrNotFound) {
		http.Error(w, "Failed to remove share", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/surveys/%d/edit?unshared=1#sharing", sv.ID), http.StatusSeeOther)
}

func (s *Server) handleReassignSurveyOwner(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil || !verifyCSRF(r) {
		http.Error(w, "Forbidden: invalid CSRF token", http.StatusForbidden)
		return
	}

	newOwnerID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("owner_id")), 10, 64)
	if err != nil || newOwnerID <= 0 {
		http.Error(w, "Invalid target owner", http.StatusUnprocessableEntity)
		return
	}

	if err := s.DB.ReassignSurveyOwner(id, newOwnerID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Failed to reassign owner", http.StatusInternalServerError)
		return
	}

	switch r.FormValue("return_to") {
	case "admin_users":
		http.Redirect(w, r, "/admin/users?reassigned=1", http.StatusSeeOther)
	case "others":
		http.Redirect(w, r, "/surveys?tab=others&reassigned=1", http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("/surveys/%d/edit?reassigned=1#sharing", id), http.StatusSeeOther)
	}
}
