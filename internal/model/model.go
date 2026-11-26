package model

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// QuestionType identifies one of the supported survey block types.
type QuestionType string

const (
	TypeShortText      QuestionType = "short_text"
	TypeLongText       QuestionType = "long_text"
	TypeSingleChoice   QuestionType = "single_choice"
	TypeMultipleChoice QuestionType = "multiple_choice"
	TypeDropdown       QuestionType = "dropdown"
	TypeRating         QuestionType = "rating"
)

const (
	RoleAdmin  = "admin"
	RoleMember = "member"

	PermResponsesOnly = "responses_only"
	PermCoEditor      = "co_editor"
)

// SurveyAccess represents a user's resolved permission level on a specific survey.
type SurveyAccess string

const (
	AccessNone          SurveyAccess = ""
	AccessResponsesOnly SurveyAccess = "responses_only"
	AccessCoEditor      SurveyAccess = "co_editor"
	AccessOwner         SurveyAccess = "owner"
	AccessAdmin         SurveyAccess = "admin"
)

// CanViewResponses returns true if the access level permits viewing responses and exporting CSV.
func (a SurveyAccess) CanViewResponses() bool {
	return a == AccessResponsesOnly || a == AccessCoEditor || a == AccessOwner || a == AccessAdmin
}

// CanEdit returns true if the access level permits editing survey metadata, questions, and branching.
func (a SurveyAccess) CanEdit() bool {
	return a == AccessCoEditor || a == AccessOwner || a == AccessAdmin
}

// CanToggle returns true if the access level permits toggling survey active/closed status.
func (a SurveyAccess) CanToggle() bool {
	return a == AccessCoEditor || a == AccessOwner || a == AccessAdmin
}

// CanDelete returns true if the access level permits deleting the survey.
func (a SurveyAccess) CanDelete() bool {
	return a == AccessOwner || a == AccessAdmin
}

// CanManageShares returns true if the access level permits managing shared collaborators.
func (a SurveyAccess) CanManageShares() bool {
	return a == AccessOwner || a == AccessAdmin
}

// User represents an authenticated user account (max controlled by MAX_USERS).
type User struct {
	ID           int64
	Email        string
	Name         string
	PasswordHash string
	Role         string
	CreatedAt    time.Time
}

func (u User) DisplayName() string {
	if name := strings.TrimSpace(u.Name); name != "" {
		return name
	}
	return u.Email
}

func (u User) DisplayLabel() string {
	name := strings.TrimSpace(u.Name)
	if name != "" && u.Email != "" && !strings.EqualFold(name, u.Email) {
		return name + " (" + u.Email + ")"
	}
	if name != "" {
		return name
	}
	return u.Email
}

// IsAdmin returns true when the user has the admin role.
func (u User) IsAdmin() bool {
	return u.Role == RoleAdmin
}

// NormalizeRole returns "admin" if role is "admin", otherwise "member".
func NormalizeRole(role string) string {
	if strings.EqualFold(strings.TrimSpace(role), RoleAdmin) {
		return RoleAdmin
	}
	return RoleMember
}

const (
	TokenTypeInvite = "invite"
	TokenTypeReset  = "reset"
)

// AppSettings holds persistent instance-wide configuration stored in SQLite.
type AppSettings struct {
	ResendAPIKey    string
	ResendFromEmail string
	AppBaseURL      string
}

// IsEmailConfigured returns true when both a Resend API key and From email are set.
func (s AppSettings) IsEmailConfigured() bool {
	return strings.TrimSpace(s.ResendAPIKey) != "" && strings.TrimSpace(s.ResendFromEmail) != ""
}

// HasAPIKey returns true when a Resend API key is stored.
func (s AppSettings) HasAPIKey() bool {
	return strings.TrimSpace(s.ResendAPIKey) != ""
}

// MaskedAPIKey returns a safe placeholder string representing a saved Resend API key.
func (s AppSettings) MaskedAPIKey() string {
	k := strings.TrimSpace(s.ResendAPIKey)
	if k == "" {
		return ""
	}
	if strings.HasPrefix(k, "re_") {
		return "re_••••••••••••"
	}
	return "••••••••••••"
}

// AuthToken represents an invitation or password-reset token record (hashed only).
type AuthToken struct {
	ID        int64
	TokenHash string
	Type      string
	Email     string
	Name      string
	Role      string
	UserID    sql.NullInt64
	ExpiresAt time.Time
	UsedAt    sql.NullTime
	CreatedAt time.Time
}

// SurveyShare grants another workspace user access to a survey.
type SurveyShare struct {
	ID         int64
	SurveyID   int64
	UserID     int64
	UserEmail  string
	UserName   string
	UserRole   string
	Permission string
	CreatedAt  time.Time
}

func (sh SurveyShare) DisplayName() string {
	if name := strings.TrimSpace(sh.UserName); name != "" {
		return name
	}
	return sh.UserEmail
}

func (sh SurveyShare) DisplayLabel() string {
	name := strings.TrimSpace(sh.UserName)
	if name != "" && sh.UserEmail != "" && !strings.EqualFold(name, sh.UserEmail) {
		return name + " (" + sh.UserEmail + ")"
	}
	if name != "" {
		return name
	}
	return sh.UserEmail
}

// Session represents an active browser login session with CSRF token.
type Session struct {
	Token     string
	UserID    int64
	CSRFToken string
	ExpiresAt time.Time
}

// Section groups related questions and can serve as a main path step or branch target.
type Section struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Questions   []Question `json:"questions"`
}

// Question defines a single block inside a survey section.
type Question struct {
	ID          string            `json:"id"`
	Type        QuestionType      `json:"type"`
	Label       string            `json:"label"`
	Required    bool              `json:"required"`
	Options     []string          `json:"options,omitempty"`
	RatingScale string            `json:"ratingScale,omitempty"`  // "stars5" or "nps10"
	BranchRules map[string]string `json:"branch_rules,omitempty"` // option_value -> target_section_id
}

// QuestionItem pairs a Question with its parent Section metadata for flat indexing.
type QuestionItem struct {
	FlatIndex    int
	SectionIndex int
	SectionID    string
	SectionTitle string
	Question     Question
}

// RoutingQuestion identifies a Single Choice question with active branch rules.
type RoutingQuestion struct {
	SectionID    string
	SectionTitle string
	Question     Question
}

// NeedsOptions returns true for question types that require a list of choices.
func (q Question) NeedsOptions() bool {
	return q.Type == TypeSingleChoice || q.Type == TypeMultipleChoice || q.Type == TypeDropdown
}

// HasBranchRules returns true when a single-choice question routes at least one option.
func (q Question) HasBranchRules() bool {
	return q.Type == TypeSingleChoice && len(q.BranchRules) > 0
}

// RatingValues returns the ordered slice of numeric labels for a rating question.
func (q Question) RatingValues() []string {
	if q.RatingScale == "nps10" {
		return []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}
	}
	return []string{"1", "2", "3", "4", "5"}
}

// Survey represents a survey and its parsed section list.
type Survey struct {
	ID              int64
	Slug            string
	Title           string
	Description     string
	IsActive        bool
	SchemaJSON      string
	Sections        []Section
	OwnerID         sql.NullInt64
	OwnerEmail      string
	OwnerName       string
	SharePermission string
	ResponseCount   int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (sv Survey) OwnerDisplayName() string {
	if name := strings.TrimSpace(sv.OwnerName); name != "" {
		return name
	}
	return sv.OwnerEmail
}

// AllQuestions returns all questions across all sections in schema order.
func (sv Survey) AllQuestions() []Question {
	var out []Question
	for _, sec := range sv.Sections {
		out = append(out, sec.Questions...)
	}
	return out
}

// AllQuestionItems returns flattened question items with section metadata.
func (sv Survey) AllQuestionItems() []QuestionItem {
	var out []QuestionItem
	flat := 0
	for sIdx, sec := range sv.Sections {
		for _, q := range sec.Questions {
			out = append(out, QuestionItem{
				FlatIndex:    flat,
				SectionIndex: sIdx,
				SectionID:    sec.ID,
				SectionTitle: sec.Title,
				Question:     q,
			})
			flat++
		}
	}
	return out
}

// HasBranching reports whether any question in the survey defines branch routing rules.
func (sv Survey) HasBranching() bool {
	for _, sec := range sv.Sections {
		for _, q := range sec.Questions {
			if q.HasBranchRules() {
				return true
			}
		}
	}
	return false
}

// RoutingQuestions returns all questions in the survey that have active branch rules.
func (sv Survey) RoutingQuestions() []RoutingQuestion {
	var out []RoutingQuestion
	for _, sec := range sv.Sections {
		for _, q := range sec.Questions {
			if q.HasBranchRules() {
				out = append(out, RoutingQuestion{
					SectionID:    sec.ID,
					SectionTitle: sec.Title,
					Question:     q,
				})
			}
		}
	}
	return out
}

// Response represents a single survey submission.
type Response struct {
	ID          int64
	SurveyID    int64
	Answers     map[string]any
	SubmittedAt time.Time
}

// BarItem represents a single bar in pure-CSS horizontal bar charts.
type BarItem struct {
	Label   string
	Count   int
	Percent float64
}

// QuestionSummary holds aggregated analytics for one question.
type QuestionSummary struct {
	Question      Question
	AnsweredCount int
	IsChartable   bool
	IsRating      bool
	AverageScore  float64
	Bars          []BarItem
	TextSamples   []string
}

// SectionSummary groups question summaries under their parent section.
type SectionSummary struct {
	Section   Section
	Questions []QuestionSummary
}

// SurveyAnalytics holds aggregated stats for the summary view.
type SurveyAnalytics struct {
	TotalResponses int
	Sections       []SectionSummary
}

// ValidateAndNormalizeSections parses raw JSON as []Section, validates sections,
// questions, options, and single-choice branch rules, assigns missing IDs, and returns
// normalized sections plus canonical JSON.
func ValidateAndNormalizeSections(raw string) ([]Section, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "[]"
	}
	var sections []Section
	if err := json.Unmarshal([]byte(raw), &sections); err != nil {
		return nil, "", errors.New("invalid survey sections JSON")
	}
	if len(sections) == 0 {
		return nil, "", errors.New("please add at least one section to the survey")
	}

	seenSecIDs := make(map[string]bool, len(sections))
	seenQIDs := make(map[string]bool)
	normalized := make([]Section, 0, len(sections))
	totalQuestions := 0

	// Pass 1: normalize section IDs, titles, descriptions, and questions.
	for sIdx, sec := range sections {
		sec.Title = strings.TrimSpace(sec.Title)
		if sec.Title == "" {
			sec.Title = fmt.Sprintf("Section %d", sIdx+1)
		}
		sec.Description = strings.TrimSpace(sec.Description)

		sec.ID = strings.TrimSpace(sec.ID)
		if sec.ID == "" || seenSecIDs[sec.ID] {
			sec.ID = newPrefixedID("sec_")
		}
		seenSecIDs[sec.ID] = true

		if len(sec.Questions) == 0 {
			return nil, "", fmt.Errorf("section %q must contain at least one question", sec.Title)
		}

		normQs := make([]Question, 0, len(sec.Questions))
		for qIdx, q := range sec.Questions {
			q.Label = strings.TrimSpace(q.Label)
			if q.Label == "" {
				return nil, "", fmt.Errorf("question #%d in %q is missing a prompt", qIdx+1, sec.Title)
			}
			if !isValidQuestionType(q.Type) {
				return nil, "", fmt.Errorf("question %q has unsupported type %q", q.Label, q.Type)
			}

			q.ID = strings.TrimSpace(q.ID)
			if q.ID == "" || seenQIDs[q.ID] {
				q.ID = newPrefixedID("q_")
			}
			seenQIDs[q.ID] = true

			if q.NeedsOptions() {
				cleanOpts := make([]string, 0, len(q.Options))
				seenOpt := make(map[string]bool, len(q.Options))
				for _, opt := range q.Options {
					opt = strings.TrimSpace(opt)
					if opt != "" && !seenOpt[opt] {
						cleanOpts = append(cleanOpts, opt)
						seenOpt[opt] = true
					}
				}
				if len(cleanOpts) == 0 {
					return nil, "", fmt.Errorf("question %q requires at least one non-empty option", q.Label)
				}
				q.Options = cleanOpts
			} else {
				q.Options = nil
			}

			if q.Type == TypeRating {
				if q.RatingScale != "nps10" {
					q.RatingScale = "stars5"
				}
			} else {
				q.RatingScale = ""
			}

			if q.Type != TypeSingleChoice {
				q.BranchRules = nil
			}

			normQs = append(normQs, q)
			totalQuestions++
		}
		sec.Questions = normQs
		normalized = append(normalized, sec)
	}

	if totalQuestions == 0 {
		return nil, "", errors.New("please add at least one question to the survey")
	}

	// Pass 2: validate branch_rules targets and enforce at most one routing question per section.
	entrySecID := normalized[0].ID
	for sIdx := range normalized {
		sec := &normalized[sIdx]
		routingCount := 0
		for qIdx := range sec.Questions {
			q := &sec.Questions[qIdx]
			if q.Type != TypeSingleChoice || len(q.BranchRules) == 0 {
				q.BranchRules = nil
				continue
			}

			optSet := make(map[string]bool, len(q.Options))
			for _, opt := range q.Options {
				optSet[opt] = true
			}

			cleanRules := make(map[string]string)
			for opt, targetID := range q.BranchRules {
				targetID = strings.TrimSpace(targetID)
				if !optSet[opt] || targetID == "" {
					continue
				}
				if !seenSecIDs[targetID] || targetID == sec.ID || targetID == entrySecID {
					continue
				}
				cleanRules[opt] = targetID
			}

			if len(cleanRules) == 0 {
				q.BranchRules = nil
			} else {
				routingCount++
				if routingCount > 1 {
					return nil, "", fmt.Errorf("section %q can only have one question with branch routing enabled", sec.Title)
				}
				q.BranchRules = cleanRules
			}
		}
	}

	b, err := json.Marshal(normalized)
	if err != nil {
		return nil, "", err
	}
	return normalized, string(b), nil
}

// ResolveActivePath computes the respondent's ordered active sections using linear-merge routing:
// - Any section targeted by any branch_rules is a Branch Section (skipped unless routed to).
// - Non-targeted sections form the Main Path in schema order.
// - After completing a routed Branch Section, flow merges back to the next Main Path section.
func ResolveActivePath(sections []Section, singleAnswers map[string]string) []Section {
	if len(sections) == 0 {
		return nil
	}

	secByID := make(map[string]Section, len(sections))
	branchTargets := make(map[string]bool)
	for _, sec := range sections {
		secByID[sec.ID] = sec
		for _, q := range sec.Questions {
			for _, targetID := range q.BranchRules {
				if targetID != "" && targetID != sec.ID {
					branchTargets[targetID] = true
				}
			}
		}
	}

	// Ensure every target ID actually exists.
	for id := range branchTargets {
		if _, ok := secByID[id]; !ok {
			delete(branchTargets, id)
		}
	}

	mainPath := make([]Section, 0, len(sections))
	for _, sec := range sections {
		if !branchTargets[sec.ID] {
			mainPath = append(mainPath, sec)
		}
	}
	if len(mainPath) == 0 {
		mainPath = append(mainPath, sections[0])
	}

	active := make([]Section, 0, len(sections))
	visited := make(map[string]bool, len(sections))

	findRoutingTarget := func(sec Section) string {
		for _, q := range sec.Questions {
			if !q.HasBranchRules() {
				continue
			}
			ans := strings.TrimSpace(singleAnswers[q.ID])
			if ans == "" {
				continue
			}
			if targetID := q.BranchRules[ans]; targetID != "" {
				if _, ok := secByID[targetID]; ok {
					return targetID
				}
			}
		}
		return ""
	}

	for _, ms := range mainPath {
		if visited[ms.ID] {
			continue
		}
		visited[ms.ID] = true
		active = append(active, ms)

		targetID := findRoutingTarget(ms)
		for targetID != "" && !visited[targetID] {
			bSec := secByID[targetID]
			visited[bSec.ID] = true
			active = append(active, bSec)
			targetID = findRoutingTarget(bSec)
		}
	}

	return active
}

// SingleAnswerMap extracts single string answers from a stored response map for path resolution.
func SingleAnswerMap(answers map[string]any) map[string]string {
	out := make(map[string]string, len(answers))
	for k, v := range answers {
		if s, ok := v.(string); ok && s != "" {
			out[k] = s
		}
	}
	return out
}

// FormatPathTaken returns a readable arrow-separated list of sections visited by a response.
func FormatPathTaken(sections []Section, answers map[string]any) string {
	visited := ResolveActivePath(sections, SingleAnswerMap(answers))
	if len(visited) == 0 {
		return ""
	}
	names := make([]string, 0, len(visited))
	for i, sec := range visited {
		title := strings.TrimSpace(sec.Title)
		if title == "" {
			title = fmt.Sprintf("Section %d", i+1)
		}
		names = append(names, title)
	}
	return strings.Join(names, " → ")
}

func isValidQuestionType(t QuestionType) bool {
	switch t {
	case TypeShortText, TypeLongText, TypeSingleChoice, TypeMultipleChoice, TypeDropdown, TypeRating:
		return true
	default:
		return false
	}
}

func newPrefixedID(prefix string) string {
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return prefix + hex.EncodeToString(buf[:])
}

// AnswerSlice converts a stored JSON answer value (string or []any/[]string) into a string slice.
func AnswerSlice(v any) []string {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case string:
		if val == "" {
			return nil
		}
		return []string{val}
	case []string:
		out := make([]string, 0, len(val))
		for _, s := range val {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "" {
			return nil
		}
		return []string{s}
	}
}

// FormatAnswer formats a stored answer value for table display or CSV export.
func FormatAnswer(v any) string {
	parts := AnswerSlice(v)
	return strings.Join(parts, "; ")
}
