package handler

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"branchask/internal/db"
	"branchask/internal/model"
)

const responsesPerPage = 25

type tableRow struct {
	ID          int64
	SubmittedAt time.Time
	PathTaken   string
	Cells       []string
}

type filterOption struct {
	QuestionID string
	Value      string
	Count      int
	Active     bool
	URL        string
}

type filterGroup struct {
	QuestionID    string
	QuestionLabel string
	SectionTitle  string
	Options       []filterOption
}

type responsesPageData struct {
	BaseData
	Survey         model.Survey
	CanEdit        bool
	AllQuestions   []model.Question
	HasBranching  bool
	View          string // "summary" or "table"
	FilterQ       string
	FilterV       string
	FilterGroups  []filterGroup
	FilteredCount int
	ClearFilterURL string
	ExportCSVURL  string
	Analytics     model.SurveyAnalytics
	Rows          []tableRow
	Page          int
	TotalPages    int
	HasPrev       bool
	HasNext       bool
	PrevPage      int
	NextPage      int
	PrevPageURL   string
	NextPageURL   string
	SummaryTabURL string
	TableTabURL   string
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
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
	if !access.CanViewResponses() {
		http.Error(w, "Forbidden: you do not have permission to view responses for this survey", http.StatusForbidden)
		return
	}

	view := r.URL.Query().Get("view")
	if view != "table" {
		view = "summary"
	}

	fq := strings.TrimSpace(r.URL.Query().Get("fq"))
	fv := strings.TrimSpace(r.URL.Query().Get("fv"))
	if fq == "" || fv == "" {
		fq = ""
		fv = ""
	}

	allQuestions := sv.AllQuestions()
	hasBranching := sv.HasBranching()
	routingQs := sv.RoutingQuestions()

	// Validate filter params belong to an actual routing question + option.
	if fq != "" {
		validFilter := false
		for _, rq := range routingQs {
			if rq.Question.ID == fq && slices.Contains(rq.Question.Options, fv) {
				validFilter = true
				break
			}
		}
		if !validFilter {
			fq = ""
			fv = ""
		}
	}

	type qAcc struct {
		answered int
		counts   map[string]int
		sumScore int
		texts    []string
	}

	filterCounts := make(map[string]map[string]int, len(routingQs))
	for _, rq := range routingQs {
		filterCounts[rq.Question.ID] = make(map[string]int, len(rq.Question.Options))
	}

	accs := make([]qAcc, len(allQuestions))
	for i := range accs {
		accs[i].counts = make(map[string]int)
	}

	var matchedRows []model.Response
	filteredTotal := 0

	err = s.DB.StreamResponses(sv.ID, func(respID int64, submittedAt time.Time, answers map[string]any) error {
		// Always accumulate decision-choice filter counts across all responses.
		for _, rq := range routingQs {
			for _, ans := range model.AnswerSlice(answers[rq.Question.ID]) {
				filterCounts[rq.Question.ID][ans]++
			}
		}

		if fq != "" && !slices.Contains(model.AnswerSlice(answers[fq]), fv) {
			return nil
		}

		filteredTotal++
		if view == "summary" {
			for i, q := range allQuestions {
				vals := model.AnswerSlice(answers[q.ID])
				if len(vals) == 0 {
					continue
				}
				accs[i].answered++

				switch q.Type {
				case model.TypeSingleChoice, model.TypeMultipleChoice, model.TypeDropdown:
					for _, v := range vals {
						accs[i].counts[v]++
					}
				case model.TypeRating:
					v := vals[0]
					accs[i].counts[v]++
					if num, err := strconv.Atoi(v); err == nil {
						accs[i].sumScore += num
					}
				case model.TypeShortText, model.TypeLongText:
					if len(accs[i].texts) >= 10 {
						copy(accs[i].texts, accs[i].texts[1:])
						accs[i].texts[9] = vals[0]
					} else {
						accs[i].texts = append(accs[i].texts, vals[0])
					}
				}
			}
		} else {
			matchedRows = append(matchedRows, model.Response{
				ID:          respID,
				SurveyID:    sv.ID,
				Answers:     answers,
				SubmittedAt: submittedAt,
			})
		}
		return nil
	})
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	buildURL := func(targetView, qID, optVal string, page int) string {
		vals := url.Values{}
		vals.Set("view", targetView)
		if qID != "" && optVal != "" {
			vals.Set("fq", qID)
			vals.Set("fv", optVal)
		}
		if page > 1 {
			vals.Set("page", strconv.Itoa(page))
		}
		return fmt.Sprintf("/surveys/%d/responses?%s", sv.ID, vals.Encode())
	}

	filterGroups := make([]filterGroup, 0, len(routingQs))
	for _, rq := range routingQs {
		opts := make([]filterOption, 0, len(rq.Question.Options))
		for _, opt := range rq.Question.Options {
			opts = append(opts, filterOption{
				QuestionID: rq.Question.ID,
				Value:      opt,
				Count:      filterCounts[rq.Question.ID][opt],
				Active:     fq == rq.Question.ID && fv == opt,
				URL:        buildURL(view, rq.Question.ID, opt, 1),
			})
		}
		filterGroups = append(filterGroups, filterGroup{
			QuestionID:    rq.Question.ID,
			QuestionLabel: rq.Question.Label,
			SectionTitle:  rq.SectionTitle,
			Options:       opts,
		})
	}

	exportURL := fmt.Sprintf("/surveys/%d/export.csv", sv.ID)
	if fq != "" {
		ev := url.Values{}
		ev.Set("fq", fq)
		ev.Set("fv", fv)
		exportURL += "?" + ev.Encode()
	}

	base := s.baseData(r, "Responses: "+sv.Title)
	base.NavActive = "surveys"

	data := responsesPageData{
		BaseData:       base,
		Survey:         sv,
		CanEdit:        access.CanEdit(),
		AllQuestions:   allQuestions,
		HasBranching:   hasBranching,
		View:           view,
		FilterQ:        fq,
		FilterV:        fv,
		FilterGroups:   filterGroups,
		FilteredCount:  filteredTotal,
		ClearFilterURL: buildURL(view, "", "", 1),
		ExportCSVURL:   exportURL,
		SummaryTabURL:  buildURL("summary", fq, fv, 1),
		TableTabURL:    buildURL("table", fq, fv, 1),
	}

	if view == "summary" {
		var cohortSecSet map[string]bool
		if fq != "" {
			cohortPath := model.ResolveActivePath(sv.Sections, map[string]string{fq: fv})
			cohortSecSet = make(map[string]bool, len(cohortPath))
			for _, sec := range cohortPath {
				cohortSecSet[sec.ID] = true
			}
		}

		sectionSummaries := make([]model.SectionSummary, 0, len(sv.Sections))
		flatIdx := 0
		for _, sec := range sv.Sections {
			qSummaries := make([]model.QuestionSummary, 0, len(sec.Questions))
			secHasAnswers := false

			for _, q := range sec.Questions {
				acc := accs[flatIdx]
				flatIdx++
				if acc.answered > 0 {
					secHasAnswers = true
				}

				qs := model.QuestionSummary{
					Question:      q,
					AnsweredCount: acc.answered,
				}

				switch q.Type {
				case model.TypeSingleChoice, model.TypeMultipleChoice, model.TypeDropdown:
					qs.IsChartable = true
					qs.Bars = make([]model.BarItem, 0, len(q.Options))
					for _, opt := range q.Options {
						c := acc.counts[opt]
						pct := 0.0
						if acc.answered > 0 {
							pct = float64(c) * 100.0 / float64(acc.answered)
						}
						qs.Bars = append(qs.Bars, model.BarItem{
							Label:   opt,
							Count:   c,
							Percent: pct,
						})
					}

				case model.TypeRating:
					qs.IsChartable = true
					qs.IsRating = true
					if acc.answered > 0 {
						qs.AverageScore = float64(acc.sumScore) / float64(acc.answered)
					}
					ratingVals := q.RatingValues()
					qs.Bars = make([]model.BarItem, 0, len(ratingVals))
					for _, rv := range ratingVals {
						c := acc.counts[rv]
						pct := 0.0
						if acc.answered > 0 {
							pct = float64(c) * 100.0 / float64(acc.answered)
						}
						label := rv
						if q.RatingScale != "nps10" {
							if rv == "1" {
								label = "1 star"
							} else {
								label = rv + " stars"
							}
						}
						qs.Bars = append(qs.Bars, model.BarItem{
							Label:   label,
							Count:   c,
							Percent: pct,
						})
					}

				case model.TypeShortText, model.TypeLongText:
					n := len(acc.texts)
					reversed := make([]string, n)
					for j := 0; j < n; j++ {
						reversed[j] = acc.texts[n-1-j]
					}
					qs.TextSamples = reversed
				}

				qSummaries = append(qSummaries, qs)
			}

			// When filtering by a decision cohort, hide skipped sections that have 0 answers.
			if fq != "" && !cohortSecSet[sec.ID] && !secHasAnswers {
				continue
			}

			sectionSummaries = append(sectionSummaries, model.SectionSummary{
				Section:   sec,
				Questions: qSummaries,
			})
		}

		data.Analytics = model.SurveyAnalytics{
			TotalResponses: filteredTotal,
			Sections:       sectionSummaries,
		}
	} else {
		// Reverse matchedRows so newest response appears first.
		for i, j := 0, len(matchedRows)-1; i < j; i, j = i+1, j-1 {
			matchedRows[i], matchedRows[j] = matchedRows[j], matchedRows[i]
		}

		page := 1
		if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
			page = p
		}
		totalPages := (filteredTotal + responsesPerPage - 1) / responsesPerPage
		if totalPages < 1 {
			totalPages = 1
		}
		if page > totalPages {
			page = totalPages
		}
		start := (page - 1) * responsesPerPage
		end := start + responsesPerPage
		if start > len(matchedRows) {
			start = len(matchedRows)
		}
		if end > len(matchedRows) {
			end = len(matchedRows)
		}

		pageSlice := matchedRows[start:end]
		tableRows := make([]tableRow, 0, len(pageSlice))
		for _, rr := range pageSlice {
			visitedQSet := visitedQuestionSet(sv.Sections, rr.Answers)
			cells := make([]string, len(allQuestions))
			for i, q := range allQuestions {
				if visitedQSet[q.ID] {
					cells[i] = model.FormatAnswer(rr.Answers[q.ID])
				} else {
					cells[i] = ""
				}
			}
			pathTaken := ""
			if hasBranching {
				pathTaken = model.FormatPathTaken(sv.Sections, rr.Answers)
			}
			tableRows = append(tableRows, tableRow{
				ID:          rr.ID,
				SubmittedAt: rr.SubmittedAt,
				PathTaken:   pathTaken,
				Cells:       cells,
			})
		}

		data.Rows = tableRows
		data.Page = page
		data.TotalPages = totalPages
		data.HasPrev = page > 1
		data.HasNext = page < totalPages
		data.PrevPage = page - 1
		data.NextPage = page + 1
		if data.HasPrev {
			data.PrevPageURL = buildURL("table", fq, fv, data.PrevPage)
		}
		if data.HasNext {
			data.NextPageURL = buildURL("table", fq, fv, data.NextPage)
		}
	}

	s.render(w, http.StatusOK, "responses.html", data)
}

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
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
	if !access.CanViewResponses() {
		http.Error(w, "Forbidden: you do not have permission to view responses for this survey", http.StatusForbidden)
		return
	}

	fq := strings.TrimSpace(r.URL.Query().Get("fq"))
	fv := strings.TrimSpace(r.URL.Query().Get("fv"))
	if fq == "" || fv == "" {
		fq = ""
		fv = ""
	}

	allQuestions := sv.AllQuestions()
	hasBranching := sv.HasBranching()

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="survey-%s-responses.csv"`, sv.Slug))

	cw := csv.NewWriter(w)
	fixedCols := 2
	if hasBranching {
		fixedCols = 3
	}

	header := make([]string, 0, fixedCols+len(allQuestions))
	header = append(header, "Response ID", "Submitted At (UTC)")
	if hasBranching {
		header = append(header, "Path Taken")
	}
	for _, q := range allQuestions {
		header = append(header, sanitizeCSVCell(q.Label))
	}
	if err := cw.Write(header); err != nil {
		return
	}

	rowBuf := make([]string, fixedCols+len(allQuestions))
	err = s.DB.StreamResponses(sv.ID, func(respID int64, submittedAt time.Time, answers map[string]any) error {
		if fq != "" && !slices.Contains(model.AnswerSlice(answers[fq]), fv) {
			return nil
		}

		rowBuf[0] = strconv.FormatInt(respID, 10)
		rowBuf[1] = submittedAt.UTC().Format(time.RFC3339)
		if hasBranching {
			rowBuf[2] = sanitizeCSVCell(model.FormatPathTaken(sv.Sections, answers))
		}

		visitedQSet := visitedQuestionSet(sv.Sections, answers)
		for i, q := range allQuestions {
			if visitedQSet[q.ID] {
				rowBuf[fixedCols+i] = sanitizeCSVCell(model.FormatAnswer(answers[q.ID]))
			} else {
				rowBuf[fixedCols+i] = ""
			}
		}
		if err := cw.Write(rowBuf); err != nil {
			return err
		}
		cw.Flush()
		return cw.Error()
	})
	if err != nil {
		return
	}
	cw.Flush()
}

// sanitizeCSVCell mitigates spreadsheet formula injection by prefixing leading
// formula trigger characters with a single quote.
func sanitizeCSVCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

func visitedQuestionSet(sections []model.Section, answers map[string]any) map[string]bool {
	visited := model.ResolveActivePath(sections, model.SingleAnswerMap(answers))
	qSet := make(map[string]bool)
	for _, sec := range visited {
		for _, q := range sec.Questions {
			qSet[q.ID] = true
		}
	}
	return qSet
}
