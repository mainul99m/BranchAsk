package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"branchask/internal/db"
	"branchask/internal/model"
)

type publicSurveyData struct {
	BaseData
	Survey        model.Survey
	Values        map[string]string
	MultiValues   map[string]map[string]bool
	Errors        map[string]string
	PayloadJSON   string
	EstimatedTime string
}

type runnerPayload struct {
	Sections    []model.Section            `json:"sections"`
	HasWelcome  bool                       `json:"hasWelcome"`
	Values      map[string]string          `json:"values"`
	MultiValues map[string]map[string]bool `json:"multiValues"`
	Errors      map[string]string          `json:"errors"`
}

type publicStateData struct {
	BaseData
	Survey   model.Survey
	NotFound bool
}

func (s *Server) handlePublicSurvey(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	sv, err := s.DB.GetSurveyBySlug(slug)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			base := s.baseData(r, "Survey Not Found")
			base.IsPublic = true
			s.render(w, http.StatusNotFound, "public_closed.html", publicStateData{
				BaseData: base,
				NotFound: true,
			})
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if !sv.IsActive {
		base := s.baseData(r, sv.Title+" — Closed")
		base.IsPublic = true
		s.render(w, http.StatusOK, "public_closed.html", publicStateData{
			BaseData: base,
			Survey:   sv,
		})
		return
	}

	base := s.baseData(r, sv.Title)
	base.IsPublic = true
	s.render(w, http.StatusOK, "public_survey.html", newPublicSurveyData(base, sv, map[string]string{}, map[string]map[string]bool{}, map[string]string{}))
}

func (s *Server) handlePublicSubmit(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	sv, err := s.DB.GetSurveyBySlug(slug)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			base := s.baseData(r, "Survey Not Found")
			base.IsPublic = true
			s.render(w, http.StatusNotFound, "public_closed.html", publicStateData{
				BaseData: base,
				NotFound: true,
			})
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if !sv.IsActive {
		base := s.baseData(r, sv.Title+" — Closed")
		base.IsPublic = true
		s.render(w, http.StatusGone, "public_closed.html", publicStateData{
			BaseData: base,
			Survey:   sv,
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Submission too large or malformed", http.StatusBadRequest)
		return
	}

	// Honeypot spam field: silently accept bots without polluting results.
	if strings.TrimSpace(r.FormValue("_hp_website")) != "" {
		http.Redirect(w, r, fmt.Sprintf("/s/%s/thanks", sv.Slug), http.StatusSeeOther)
		return
	}

	// Extract single-choice answers first so we can resolve the respondent's active path.
	allQuestions := sv.AllQuestions()
	rawSingleAnswers := make(map[string]string, len(allQuestions))
	for _, q := range allQuestions {
		if q.Type == model.TypeSingleChoice {
			rawSingleAnswers[q.ID] = strings.TrimSpace(r.FormValue("q_" + q.ID))
		}
	}

	activeSections := model.ResolveActivePath(sv.Sections, rawSingleAnswers)

	answers := make(map[string]any, len(allQuestions))
	values := make(map[string]string, len(allQuestions))
	multiValues := make(map[string]map[string]bool)
	fieldErrors := make(map[string]string)

	// Validate and collect ONLY questions in the respondent's visited active path;
	// answers in skipped/abandoned branches are automatically pruned.
	for _, sec := range activeSections {
		for _, q := range sec.Questions {
			fieldName := "q_" + q.ID

			switch q.Type {
			case model.TypeShortText:
				val := strings.TrimSpace(r.FormValue(fieldName))
				values[q.ID] = val
				if q.Required && val == "" {
					fieldErrors[q.ID] = "This field is required."
				} else if utf8.RuneCountInString(val) > 1000 {
					fieldErrors[q.ID] = "Response is too long (maximum 1,000 characters)."
				} else if val != "" {
					answers[q.ID] = val
				}

			case model.TypeLongText:
				val := strings.TrimSpace(r.FormValue(fieldName))
				values[q.ID] = val
				if q.Required && val == "" {
					fieldErrors[q.ID] = "This field is required."
				} else if utf8.RuneCountInString(val) > 10000 {
					fieldErrors[q.ID] = "Response is too long (maximum 10,000 characters)."
				} else if val != "" {
					answers[q.ID] = val
				}

			case model.TypeSingleChoice, model.TypeDropdown:
				val := strings.TrimSpace(r.FormValue(fieldName))
				values[q.ID] = val
				if val == "" {
					if q.Required {
						fieldErrors[q.ID] = "Please select an option."
					}
				} else if !slices.Contains(q.Options, val) {
					fieldErrors[q.ID] = "Please choose a valid option."
				} else {
					answers[q.ID] = val
				}

			case model.TypeMultipleChoice:
				selected := r.Form[fieldName]
				chosenMap := make(map[string]bool, len(selected))
				validSelected := make([]string, 0, len(selected))
				invalidChoice := false
				for _, item := range selected {
					if !slices.Contains(q.Options, item) {
						invalidChoice = true
						continue
					}
					if !chosenMap[item] {
						chosenMap[item] = true
						validSelected = append(validSelected, item)
					}
				}
				multiValues[q.ID] = chosenMap
				if invalidChoice {
					fieldErrors[q.ID] = "Please choose valid options."
				} else if q.Required && len(validSelected) == 0 {
					fieldErrors[q.ID] = "Please select at least one option."
				} else if len(validSelected) > 0 {
					answers[q.ID] = validSelected
				}

			case model.TypeRating:
				val := strings.TrimSpace(r.FormValue(fieldName))
				values[q.ID] = val
				allowed := q.RatingValues()
				if val == "" {
					if q.Required {
						fieldErrors[q.ID] = "Please select a rating."
					}
				} else if !slices.Contains(allowed, val) {
					fieldErrors[q.ID] = "Please choose a valid rating."
				} else {
					answers[q.ID] = val
				}
			}
		}
	}

	if len(fieldErrors) > 0 {
		base := s.baseData(r, sv.Title)
		base.IsPublic = true
		base.FlashError = "Please fix the highlighted fields below."
		s.render(w, http.StatusUnprocessableEntity, "public_survey.html", newPublicSurveyData(base, sv, values, multiValues, fieldErrors))
		return
	}

	answersBytes, err := json.Marshal(answers)
	if err != nil {
		http.Error(w, "Could not encode response", http.StatusInternalServerError)
		return
	}
	if err := s.DB.CreateResponse(sv.ID, string(answersBytes)); err != nil {
		http.Error(w, "Could not save response", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/s/%s/thanks", sv.Slug), http.StatusSeeOther)
}

func (s *Server) handlePublicThanks(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	sv, err := s.DB.GetSurveyBySlug(slug)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	base := s.baseData(r, "Thank You")
	base.IsPublic = true
	s.render(w, http.StatusOK, "public_thanks.html", publicStateData{
		BaseData: base,
		Survey:   sv,
	})
}

func newPublicSurveyData(base BaseData, sv model.Survey, values map[string]string, multi map[string]map[string]bool, errs map[string]string) publicSurveyData {
	sections := sv.Sections
	if sections == nil {
		sections = []model.Section{}
	}
	payloadBytes, _ := json.Marshal(runnerPayload{
		Sections:    sections,
		HasWelcome:  strings.TrimSpace(sv.Description) != "",
		Values:      values,
		MultiValues: multi,
		Errors:      errs,
	})
	return publicSurveyData{
		BaseData:      base,
		Survey:        sv,
		Values:        values,
		MultiValues:   multi,
		Errors:        errs,
		PayloadJSON:   string(payloadBytes),
		EstimatedTime: estimateSurveyTime(len(sv.AllQuestions())),
	}
}

func estimateSurveyTime(qCount int) string {
	switch {
	case qCount <= 2:
		return "Takes ~15 seconds"
	case qCount <= 4:
		return "Takes ~30 seconds"
	case qCount <= 7:
		return "Takes ~1 minute"
	default:
		mins := (qCount + 4) / 5
		if mins < 2 {
			mins = 2
		}
		return fmt.Sprintf("Takes ~%d minutes", mins)
	}
}
