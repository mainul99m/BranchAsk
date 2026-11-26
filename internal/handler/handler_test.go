package handler

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"branchask/internal/config"
	"branchask/internal/db"
	"branchask/internal/model"
)

func newTestApp(t *testing.T, cfgMutator func(*config.Config)) (*Server, *httptest.Server) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.Config{
		Port:       "8080",
		DBPath:     dbPath,
		AppName:    "TestFeedback",
		ThemeColor: "#0f766e",
		MaxUsers:   config.DefaultMaxUsers,
	}
	if cfgMutator != nil {
		cfgMutator(&cfg)
	}

	srv, err := NewServer(store, cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ts := httptest.NewServer(srv.Routes())
	t.Cleanup(ts.Close)
	return srv, ts
}

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func extractCSRF(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
	m := re.FindStringSubmatch(body)
	if len(m) < 2 {
		t.Fatalf("csrf_token not found in body")
	}
	return m[1]
}

func TestEndToEndFlow(t *testing.T) {
	// Write a temporary SVG brand icon to verify local file serving.
	iconPath := filepath.Join(t.TempDir(), "logo.svg")
	if err := os.WriteFile(iconPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"></svg>`), 0o644); err != nil {
		t.Fatalf("write icon: %v", err)
	}

	_, ts := newTestApp(t, func(cfg *config.Config) {
		cfg.BrandIconFile = iconPath
		cfg.BrandIconURL = "/brand-icon"
	})

	client := newClient(t)

	// 1. First-run redirects "/" -> "/setup"
	resp, err := client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/setup" {
		t.Fatalf("expected redirect to /setup, got %d (%s)", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Verify brand icon endpoint and theme color injection
	resp, err = client.Get(ts.URL + "/brand-icon")
	if err != nil {
		t.Fatalf("GET /brand-icon: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("unexpected /brand-icon response: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	resp, err = client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	setupBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(setupBody), "--primary: #0f766e;") || !strings.Contains(string(setupBody), `href="/brand-icon"`) {
		t.Fatalf("theme or brand icon missing from layout")
	}

	// 2. Register initial admin via /setup
	resp, err = client.PostForm(ts.URL+"/setup", url.Values{
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("POST /setup: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("expected setup redirect to /, got %d", resp.StatusCode)
	}

	// 3. Enforce 10-user maximum across active users + pending invites on /admin/users
	resp, err = client.Get(ts.URL + "/admin/users")
	if err != nil {
		t.Fatalf("GET /admin/users: %v", err)
	}
	usersBodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	csrf := extractCSRF(t, string(usersBodyBytes))

	for i := 2; i <= 10; i++ {
		resp, err = client.PostForm(ts.URL+"/admin/users/invite", url.Values{
			"csrf_token": {csrf},
			"email":      {fmt.Sprintf("user%d@example.com", i)},
		})
		if err != nil {
			t.Fatalf("POST /admin/users/invite #%d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 inviting user #%d, got %d", i, resp.StatusCode)
		}
	}

	// 11th slot must fail with 422
	resp, err = client.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {csrf},
		"email":      {"user11@example.com"},
	})
	if err != nil {
		t.Fatalf("POST /admin/users/invite #11: %v", err)
	}
	limitBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(limitBody), "Maximum limit of 10 users") {
		t.Fatalf("expected 422 limit error for 11th slot, got %d", resp.StatusCode)
	}

	// 4. Create a survey containing all 6 block types inside a Section
	sections := []model.Section{
		{
			ID:    "sec_main",
			Title: "General",
			Questions: []model.Question{
				{ID: "q_short", Type: model.TypeShortText, Label: "Your Role", Required: true},
				{ID: "q_long", Type: model.TypeLongText, Label: "Details", Required: false},
				{ID: "q_single", Type: model.TypeSingleChoice, Label: "Plan", Required: true, Options: []string{"Free", "Pro"}},
				{ID: "q_multi", Type: model.TypeMultipleChoice, Label: "Features", Required: true, Options: []string{"Fast", "Simple"}},
				{ID: "q_drop", Type: model.TypeDropdown, Label: "Region", Required: true, Options: []string{"EU", "US"}},
				{ID: "q_rate", Type: model.TypeRating, Label: "Score", Required: true, RatingScale: "stars5"},
			},
		},
	}
	schemaBytes, _ := json.Marshal(sections)

	resp, err = client.PostForm(ts.URL+"/surveys/new", url.Values{
		"csrf_token":  {csrf},
		"title":       {"Product Pulse"},
		"description": {"Quick check-in"},
		"is_active":   {"1"},
		"schema_json": {string(schemaBytes)},
	})
	if err != nil {
		t.Fatalf("POST /surveys/new: %v", err)
	}
	_ = resp.Body.Close()
	editLoc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(editLoc, "/surveys/1/edit") {
		t.Fatalf("expected redirect to /surveys/1/edit, got %d (%s)", resp.StatusCode, editLoc)
	}

	resp, err = client.Get(ts.URL + "/surveys/new")
	if err != nil {
		t.Fatalf("GET /surveys/new: %v", err)
	}
	newBodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	newBody := string(newBodyBytes)
	if strings.Contains(newBody, `title&#34;:&#34;\&#34;`) || strings.Contains(newBody, `title":"\"\"`) {
		t.Fatalf("builder payload on /surveys/new has double-quoted empty title")
	}

	resp, err = client.Get(ts.URL + editLoc)
	if err != nil {
		t.Fatalf("GET edit: %v", err)
	}
	editBodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	editBody := string(editBodyBytes)
	if strings.Contains(editBody, `\&#34;Product Pulse\&#34;`) || strings.Contains(editBody, `\"Product Pulse\"`) {
		t.Fatalf("builder payload on edit page has double-quoted title")
	}
	slugMatch := regexp.MustCompile(`/s/([a-z0-9]+)`).FindStringSubmatch(editBody)
	if len(slugMatch) < 2 {
		t.Fatalf("public slug not found on edit page")
	}
	slug := slugMatch[1]

	// 5. Public survey submission (unauthenticated client)
	pubClient := newClient(t)

	for _, asset := range []string{"/static/alpine.min.js", "/static/lucide.svg", "/static/survey-runner.js", "/static/builder.js"} {
		ar, err := pubClient.Get(ts.URL + asset)
		if err != nil {
			t.Fatalf("GET %s: %v", asset, err)
		}
		_ = ar.Body.Close()
		if ar.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d", asset, ar.StatusCode)
		}
	}

	// Verify required asterisk only renders on required fields
	resp, err = pubClient.Get(ts.URL + "/s/" + slug)
	if err != nil {
		t.Fatalf("GET /s/%s: %v", slug, err)
	}
	pubHTMLBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	pubHTML := string(pubHTMLBytes)
	if !strings.Contains(pubHTML, "Your Role <span class=\"req-mark\"") {
		t.Fatalf("expected required mark on required question 'Your Role'")
	}
	if strings.Contains(pubHTML, "Details <span class=\"req-mark\"") {
		t.Fatalf("unexpected required mark on optional question 'Details'")
	}

	// Missing required fields -> 422
	resp, err = pubClient.PostForm(ts.URL+"/s/"+slug, url.Values{
		"q_q_short": {""},
	})
	if err != nil {
		t.Fatalf("POST invalid public submit: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing required fields, got %d", resp.StatusCode)
	}

	// Valid submit -> 303 to /s/{slug}/thanks
	resp, err = pubClient.PostForm(ts.URL+"/s/"+slug, url.Values{
		"q_q_short":  {"Engineer"},
		"q_q_long":   {"Works cleanly!"},
		"q_q_single": {"Pro"},
		"q_q_multi":  {"Fast", "Simple"},
		"q_q_drop":   {"EU"},
		"q_q_rate":   {"5"},
	})
	if err != nil {
		t.Fatalf("POST valid public submit: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/s/"+slug+"/thanks" {
		t.Fatalf("expected redirect to /s/%s/thanks, got %d", slug, resp.StatusCode)
	}

	// 6. Check Summary, Table, and CSV export
	resp, err = client.Get(ts.URL + "/surveys/1/responses?view=summary")
	if err != nil {
		t.Fatalf("GET summary: %v", err)
	}
	sumBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(sumBody), "5.00") || !strings.Contains(string(sumBody), "100.0%") {
		t.Fatalf("summary analytics did not render expected metrics")
	}

	resp, err = client.Get(ts.URL + "/surveys/1/responses?view=table")
	if err != nil {
		t.Fatalf("GET table: %v", err)
	}
	tblBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(tblBody), "Engineer") || !strings.Contains(string(tblBody), "Fast; Simple") {
		t.Fatalf("table view did not render submitted answers")
	}

	resp, err = client.Get(ts.URL + "/surveys/1/export.csv")
	if err != nil {
		t.Fatalf("GET export.csv: %v", err)
	}
	csvReader := csv.NewReader(resp.Body)
	records, err := csvReader.ReadAll()
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 CSV rows (header + 1 response), got %d", len(records))
	}
	if records[1][2] != "Engineer" || records[1][5] != "Fast; Simple" || records[1][7] != "5" {
		t.Fatalf("unexpected CSV row contents: %#v", records[1])
	}

	// 7. Toggle survey closed and verify public page shows friendly closed message
	resp, err = client.PostForm(ts.URL+"/surveys/1/toggle", url.Values{"csrf_token": {csrf}})
	if err != nil {
		t.Fatalf("POST toggle: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = pubClient.Get(ts.URL + "/s/" + slug)
	if err != nil {
		t.Fatalf("GET closed public survey: %v", err)
	}
	closedBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(closedBody), "no longer accepting responses") {
		t.Fatalf("expected friendly closed message, got status %d", resp.StatusCode)
	}
}

func TestConfigMissingBrandIconGracefulFallback(t *testing.T) {
	t.Setenv("BRAND_ICON", "/nonexistent/path/logo.png")
	t.Setenv("THEME_COLOR", "javascript:alert(1)")
	cfg := config.Load()
	if cfg.BrandIconURL != "" || cfg.BrandIconFile != "" {
		t.Fatalf("expected empty brand icon on missing file, got url=%q file=%q", cfg.BrandIconURL, cfg.BrandIconFile)
	}
	if cfg.ThemeColor != config.DefaultThemeColor {
		t.Fatalf("expected fallback theme color %q, got %q", config.DefaultThemeColor, cfg.ThemeColor)
	}
}

func TestBranchedSurveyRoutingPruningAndFilter(t *testing.T) {
	_, ts := newTestApp(t, nil)
	client := newClient(t)

	// Setup admin
	resp, err := client.PostForm(ts.URL+"/setup", url.Values{
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = client.Get(ts.URL + "/surveys/new")
	if err != nil {
		t.Fatalf("GET /surveys/new: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	csrf := extractCSRF(t, string(b))

	// Create 5-section branched survey
	sections := []model.Section{
		{
			ID:    "sec_1",
			Title: "Triage",
			Questions: []model.Question{
				{
					ID:       "q_topic",
					Type:     model.TypeSingleChoice,
					Label:    "What brings you here?",
					Required: true,
					Options:  []string{"Bug / Technical Issue", "Usability / UI Feedback", "Feature Request"},
					BranchRules: map[string]string{
						"Bug / Technical Issue":   "sec_2",
						"Usability / UI Feedback": "sec_3",
						"Feature Request":         "sec_4",
					},
				},
			},
		},
		{
			ID:    "sec_2",
			Title: "Bug Report",
			Questions: []model.Question{
				{ID: "q_bug", Type: model.TypeShortText, Label: "Bug details", Required: true},
			},
		},
		{
			ID:    "sec_3",
			Title: "Usability",
			Questions: []model.Question{
				{ID: "q_use", Type: model.TypeShortText, Label: "UI note", Required: true},
			},
		},
		{
			ID:    "sec_4",
			Title: "Feature Request",
			Questions: []model.Question{
				{ID: "q_feat", Type: model.TypeShortText, Label: "Requested feature", Required: true},
			},
		},
		{
			ID:    "sec_5",
			Title: "Miscellaneous",
			Questions: []model.Question{
				{ID: "q_misc", Type: model.TypeShortText, Label: "Anything else?", Required: false},
			},
		},
	}
	schemaBytes, _ := json.Marshal(sections)

	resp, err = client.PostForm(ts.URL+"/surveys/new", url.Values{
		"csrf_token":  {csrf},
		"title":       {"Product Routing"},
		"description": {"Help us route your feedback"},
		"is_active":   {"1"},
		"schema_json": {string(schemaBytes)},
	})
	if err != nil {
		t.Fatalf("create survey: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = client.Get(ts.URL + "/surveys/1/edit")
	if err != nil {
		t.Fatalf("GET edit: %v", err)
	}
	editBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	slug := regexp.MustCompile(`/s/([a-z0-9]+)`).FindStringSubmatch(string(editBytes))[1]

	pubClient := newClient(t)

	// 1. Submit Feature Request while also sending an abandoned q_bug value (simulating switching branches)
	// Required q_bug and q_use must NOT block submission, and q_bug must be pruned!
	resp, err = pubClient.PostForm(ts.URL+"/s/"+slug, url.Values{
		"q_q_topic": {"Feature Request"},
		"q_q_bug":   {"ABANDONED BUG TEXT"},
		"q_q_feat":  {"Dark mode export"},
		"q_q_misc":  {"Keep it fast"},
	})
	if err != nil {
		t.Fatalf("submit feature: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on branched submit, got %d", resp.StatusCode)
	}

	// 2. Submit Bug Report
	resp, err = pubClient.PostForm(ts.URL+"/s/"+slug, url.Values{
		"q_q_topic": {"Bug / Technical Issue"},
		"q_q_bug":   {"Crash on save"},
		"q_q_misc":  {"Chrome 125"},
	})
	if err != nil {
		t.Fatalf("submit bug: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on bug submit, got %d", resp.StatusCode)
	}

	// 3. Check Decision Filter on Summary view (Bug cohort should hide Usability & Feature Request sections)
	resp, err = client.Get(ts.URL + "/surveys/1/responses?view=summary&fq=q_topic&fv=" + url.QueryEscape("Bug / Technical Issue"))
	if err != nil {
		t.Fatalf("GET filtered summary: %v", err)
	}
	fSumBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	fSum := string(fSumBytes)
	if !strings.Contains(fSum, "Bug details") || strings.Contains(fSum, "Requested feature") || strings.Contains(fSum, "UI note") {
		t.Fatalf("filtered summary did not hide skipped branch sections cleanly")
	}

	// 4. Check Table view ensures abandoned bug text was pruned
	resp, err = client.Get(ts.URL + "/surveys/1/responses?view=table")
	if err != nil {
		t.Fatalf("GET table: %v", err)
	}
	tblBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	tbl := string(tblBytes)
	if strings.Contains(tbl, "ABANDONED BUG TEXT") {
		t.Fatalf("abandoned branch answer was not pruned before saving")
	}
	if !strings.Contains(tbl, "Triage → Feature Request → Miscellaneous") || !strings.Contains(tbl, "Triage → Bug Report → Miscellaneous") {
		t.Fatalf("expected Path Taken labels in responses table")
	}

	// 5. Check CSV export includes Path Taken and blank skipped cells
	resp, err = client.Get(ts.URL + "/surveys/1/export.csv")
	if err != nil {
		t.Fatalf("GET csv: %v", err)
	}
	records, err := csv.NewReader(resp.Body).ReadAll()
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 CSV rows (header + 2 responses), got %d", len(records))
	}
	if records[0][2] != "Path Taken" {
		t.Fatalf("expected Path Taken column at index 2, got %q", records[0][2])
	}
	// Row 1 is Feature Request -> Bug details (col 4) and UI note (col 5) must be blank
	if records[1][2] != "Triage → Feature Request → Miscellaneous" || records[1][4] != "" || records[1][5] != "" || records[1][6] != "Dark mode export" {
		t.Fatalf("unexpected Feature Request CSV row: %#v", records[1])
	}
}

type sentResendEmail struct {
	Auth    string
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}

func TestResendInvitesAndPasswordReset(t *testing.T) {
	var sentEmails []sentResendEmail
	mockResend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload sentResendEmail
		_ = json.NewDecoder(r.Body).Decode(&payload)
		payload.Auth = r.Header.Get("Authorization")
		sentEmails = append(sentEmails, payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"email_mock_123"}`))
	}))
	defer mockResend.Close()

	srv, ts := newTestApp(t, nil)
	srv.Mailer.Endpoint = mockResend.URL

	adminClient := newClient(t)

	// Setup initial admin
	resp, err := adminClient.PostForm(ts.URL+"/setup", url.Values{
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = resp.Body.Close()

	// 1. Unconfigured /login must hide /forgot-password and show admin contact helper
	anonClient := newClient(t)
	resp, err = anonClient.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	loginUnconfBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	loginUnconf := string(loginUnconfBytes)
	if strings.Contains(loginUnconf, "/forgot-password") || !strings.Contains(loginUnconf, "Contact your workspace admin for a reset link.") {
		t.Fatalf("unconfigured /login did not render expected fallback state")
	}

	resp, err = anonClient.Get(ts.URL + "/forgot-password")
	if err != nil {
		t.Fatalf("GET /forgot-password unconfigured: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("expected unconfigured /forgot-password redirect to /login, got %d", resp.StatusCode)
	}

	// 2. Invite user while email is unconfigured -> link banner shown, raw token NOT stored in SQLite
	resp, err = adminClient.Get(ts.URL + "/admin/users")
	if err != nil {
		t.Fatalf("GET /admin/users: %v", err)
	}
	usersHTMLBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	csrf := extractCSRF(t, string(usersHTMLBytes))

	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {csrf},
		"email":      {"alice@example.com"},
	})
	if err != nil {
		t.Fatalf("POST /admin/users/invite: %v", err)
	}
	inviteBannerBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	inviteBannerHTML := string(inviteBannerBytes)
	m := regexp.MustCompile(`/invite/([A-Za-z0-9_-]+)`).FindStringSubmatch(inviteBannerHTML)
	if len(m) < 2 {
		t.Fatalf("invite link not rendered in unconfigured invite response")
	}
	oldInviteToken := m[1]

	// Confirm raw token is not stored anywhere in auth_tokens
	var rawMatches int
	if err := srv.DB.DB.QueryRow(`SELECT COUNT(*) FROM auth_tokens WHERE token_hash = ?`, oldInviteToken).Scan(&rawMatches); err != nil || rawMatches != 0 {
		t.Fatalf("raw invite token should never be stored in SQLite (matches=%d, err=%v)", rawMatches, err)
	}

	// Regenerate invite -> old token fails (400), new token works
	regenMatch := regexp.MustCompile(`/admin/invites/(\d+)/regenerate`).FindStringSubmatch(inviteBannerHTML)
	if len(regenMatch) < 2 {
		t.Fatalf("regenerate action missing from pending invites table")
	}
	inviteID := regenMatch[1]

	resp, err = adminClient.PostForm(ts.URL+"/admin/invites/"+inviteID+"/regenerate", url.Values{
		"csrf_token": {csrf},
	})
	if err != nil {
		t.Fatalf("POST regenerate: %v", err)
	}
	regenHTMLBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	m2 := regexp.MustCompile(`/invite/([A-Za-z0-9_-]+)`).FindStringSubmatch(string(regenHTMLBytes))
	if len(m2) < 2 || m2[1] == oldInviteToken {
		t.Fatalf("expected new invite token after regenerate")
	}
	newInviteToken := m2[1]

	resp, err = anonClient.Get(ts.URL + "/invite/" + oldInviteToken)
	if err != nil {
		t.Fatalf("GET old invite token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalidated invite token, got %d", resp.StatusCode)
	}

	// Create and revoke a second invite
	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {csrf},
		"email":      {"revoke-me@example.com"},
	})
	if err != nil {
		t.Fatalf("invite second user: %v", err)
	}
	revHTMLBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	revMatch := regexp.MustCompile(`/admin/invites/(\d+)/revoke`).FindStringSubmatch(string(revHTMLBytes))
	if len(revMatch) < 2 {
		t.Fatalf("revoke action missing")
	}
	resp, err = adminClient.PostForm(ts.URL+"/admin/invites/"+revMatch[1]+"/revoke", url.Values{
		"csrf_token": {csrf},
	})
	if err != nil {
		t.Fatalf("POST revoke: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on revoke, got %d", resp.StatusCode)
	}

	// 3. Accept invite in unauthenticated client -> auto-login & redirect to /surveys -> /
	aliceClient := newClient(t)
	resp, err = aliceClient.PostForm(ts.URL+"/invite/"+newInviteToken, url.Values{
		"password":         {"alicepass123"},
		"confirm_password": {"alicepass123"},
	})
	if err != nil {
		t.Fatalf("POST accept invite: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/surveys" {
		t.Fatalf("expected 303 to /surveys on invite accept, got %d (%s)", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Verify Alice is logged in on /surveys and /
	resp, err = aliceClient.Get(ts.URL + "/surveys")
	if err != nil {
		t.Fatalf("GET /surveys: %v", err)
	}
	aliceDashBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(aliceDashBytes), "alice@example.com") {
		t.Fatalf("expected authenticated 200 dashboard on /surveys for alice@example.com, got %d", resp.StatusCode)
	}

	resp, err = aliceClient.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / as Alice: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /, got %d", resp.StatusCode)
	}

	// Reusing invite token must return 400
	resp, err = anonClient.Get(ts.URL + "/invite/" + newInviteToken)
	if err != nil {
		t.Fatalf("GET reused invite: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for reused invite token, got %d", resp.StatusCode)
	}

	// 4. Admin manual Reset Link -> resets password, invalidates Alice's existing session
	aliceUser, err := srv.DB.GetUserByEmail("alice@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail(alice): %v", err)
	}
	resp, err = adminClient.PostForm(ts.URL+fmt.Sprintf("/admin/users/%d/reset-link", aliceUser.ID), url.Values{
		"csrf_token": {csrf},
	})
	if err != nil {
		t.Fatalf("POST reset-link: %v", err)
	}
	resetBannerBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resetMatch := regexp.MustCompile(`/reset-password/([A-Za-z0-9_-]+)`).FindStringSubmatch(string(resetBannerBytes))
	if len(resetMatch) < 2 {
		t.Fatalf("manual reset link missing from admin response")
	}
	manualResetToken := resetMatch[1]

	resetClient := newClient(t)
	resp, err = resetClient.PostForm(ts.URL+"/reset-password/"+manualResetToken, url.Values{
		"password":         {"newalicepass456"},
		"confirm_password": {"newalicepass456"},
	})
	if err != nil {
		t.Fatalf("POST /reset-password: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login?reset=1" {
		t.Fatalf("expected 303 to /login?reset=1, got %d", resp.StatusCode)
	}

	// Prior Alice session must be invalidated
	resp, err = aliceClient.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / with old Alice session: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("expected invalidated Alice session to redirect to /login, got %d", resp.StatusCode)
	}

	// Reusing reset token fails 400
	resp, err = resetClient.Get(ts.URL + "/reset-password/" + manualResetToken)
	if err != nil {
		t.Fatalf("GET reused reset token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for reused reset token, got %d", resp.StatusCode)
	}

	// Sign in with Alice's new password succeeds
	resp, err = resetClient.PostForm(ts.URL+"/login", url.Values{
		"email":    {"alice@example.com"},
		"password": {"newalicepass456"},
	})
	if err != nil {
		t.Fatalf("POST /login with new password: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("expected Alice login with new password to redirect to /, got %d", resp.StatusCode)
	}

	// 5. Save Resend settings, verify masked key & blank-preserves-key
	resp, err = adminClient.PostForm(ts.URL+"/admin/settings", url.Values{
		"csrf_token":        {csrf},
		"app_base_url":      {"https://surveys.example.com/"},
		"resend_api_key":    {"re_super_secret_12345"},
		"resend_from_email": {"Feedback <noreply@example.com>"},
	})
	if err != nil {
		t.Fatalf("POST /admin/settings: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 saving settings, got %d", resp.StatusCode)
	}

	resp, err = adminClient.Get(ts.URL + "/admin/settings")
	if err != nil {
		t.Fatalf("GET /admin/settings: %v", err)
	}
	settingsHTMLBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	settingsHTML := string(settingsHTMLBytes)
	if strings.Contains(settingsHTML, "re_super_secret_12345") {
		t.Fatalf("raw Resend API key leaked into HTML!")
	}
	if !strings.Contains(settingsHTML, "re_••••••••••••") {
		t.Fatalf("masked API key placeholder missing from /admin/settings")
	}

	// Update base URL with blank API key preserves existing key
	resp, err = adminClient.PostForm(ts.URL+"/admin/settings", url.Values{
		"csrf_token":        {csrf},
		"app_base_url":      {"https://feedback.example.com"},
		"resend_api_key":    {""},
		"resend_from_email": {"Feedback <noreply@example.com>"},
	})
	if err != nil {
		t.Fatalf("POST /admin/settings preserve key: %v", err)
	}
	_ = resp.Body.Close()

	savedCfg, err := srv.DB.GetSettings()
	if err != nil || savedCfg.ResendAPIKey != "re_super_secret_12345" || savedCfg.AppBaseURL != "https://feedback.example.com" {
		t.Fatalf("unexpected saved settings: %+v (err=%v)", savedCfg, err)
	}

	// 6. Send Test Email hits mock Resend
	resp, err = adminClient.PostForm(ts.URL+"/admin/settings/test", url.Values{
		"csrf_token": {csrf},
	})
	if err != nil {
		t.Fatalf("POST /admin/settings/test: %v", err)
	}
	testEmailBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(testEmailBody), "Test email sent to admin@example.com") {
		t.Fatalf("expected test email success banner, got status %d", resp.StatusCode)
	}
	if len(sentEmails) != 1 || sentEmails[0].Auth != "Bearer re_super_secret_12345" || sentEmails[0].To[0] != "admin@example.com" {
		t.Fatalf("unexpected mock Resend test email call: %+v", sentEmails)
	}

	// 7. Invite while Resend configured sends branded invite email AND displays copyable link
	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {csrf},
		"email":      {"bob@example.com"},
	})
	if err != nil {
		t.Fatalf("POST configured invite: %v", err)
	}
	bobInviteHTMLBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(bobInviteHTMLBytes), "https://feedback.example.com/invite/") {
		t.Fatalf("expected configured invite banner with AppBaseURL")
	}
	if len(sentEmails) != 2 || sentEmails[1].To[0] != "bob@example.com" || !strings.Contains(sentEmails[1].HTML, "https://feedback.example.com/invite/") {
		t.Fatalf("expected Resend invite email for bob@example.com, got %+v", sentEmails)
	}

	// 8. Configured /login shows Forgot password? and /forgot-password returns identical anti-enumeration response
	resp, err = anonClient.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET configured /login: %v", err)
	}
	loginConfBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(loginConfBytes), "/forgot-password") {
		t.Fatalf("expected Forgot password? link on configured /login")
	}

	respNoExist, err := anonClient.PostForm(ts.URL+"/forgot-password", url.Values{
		"email": {"nobody@example.com"},
	})
	if err != nil {
		t.Fatalf("POST forgot-password unknown: %v", err)
	}
	bodyNoExist, _ := io.ReadAll(respNoExist.Body)
	_ = respNoExist.Body.Close()

	respExist, err := anonClient.PostForm(ts.URL+"/forgot-password", url.Values{
		"email": {"alice@example.com"},
	})
	if err != nil {
		t.Fatalf("POST forgot-password existing: %v", err)
	}
	bodyExist, _ := io.ReadAll(respExist.Body)
	_ = respExist.Body.Close()

	if respNoExist.StatusCode != http.StatusOK || respExist.StatusCode != http.StatusOK || string(bodyNoExist) != string(bodyExist) {
		t.Fatalf("anti-enumeration failed: status %d vs %d, body match=%v", respNoExist.StatusCode, respExist.StatusCode, string(bodyNoExist) == string(bodyExist))
	}
	if len(sentEmails) != 3 || sentEmails[2].To[0] != "alice@example.com" {
		t.Fatalf("expected Resend reset email only for existing user, got %+v", sentEmails)
	}

	// 9. Use Resend-emailed reset link to change password
	emailedResetMatch := regexp.MustCompile(`https://feedback\.example\.com/reset-password/([A-Za-z0-9_-]+)`).FindStringSubmatch(sentEmails[2].Text)
	if len(emailedResetMatch) < 2 {
		t.Fatalf("reset URL missing from Resend email text: %s", sentEmails[2].Text)
	}
	resp, err = anonClient.PostForm(ts.URL+"/reset-password/"+emailedResetMatch[1], url.Values{
		"password":         {"finalpass789"},
		"confirm_password": {"finalpass789"},
	})
	if err != nil {
		t.Fatalf("POST emailed reset-password: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 after emailed password reset, got %d", resp.StatusCode)
	}

	// 10. Clear Resend settings returns /login to unconfigured fallback
	resp, err = adminClient.PostForm(ts.URL+"/admin/settings/clear", url.Values{
		"csrf_token": {csrf},
	})
	if err != nil {
		t.Fatalf("POST clear settings: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on clear settings, got %d", resp.StatusCode)
	}

	resp, err = anonClient.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login after clear: %v", err)
	}
	loginClearedBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(loginClearedBytes), "/forgot-password") || !strings.Contains(string(loginClearedBytes), "Contact your workspace admin") {
		t.Fatalf("expected unconfigured /login after clearing Resend settings")
	}
}

func TestMaxUsersConfigClamping(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", 10},
		{"not-a-number", 10},
		{"0", 1},
		{"-12", 1},
		{"1", 1},
		{"25", 25},
		{"100", 100},
		{"250", 100},
	}
	for _, tc := range cases {
		t.Setenv("MAX_USERS", tc.raw)
		cfg := config.Load()
		if cfg.MaxUsers != tc.want {
			t.Fatalf("MAX_USERS=%q: got %d, want %d", tc.raw, cfg.MaxUsers, tc.want)
		}
	}

	// Enforce MAX_USERS=2 in invite endpoint
	_, ts := newTestApp(t, func(cfg *config.Config) {
		cfg.MaxUsers = 2
	})
	adminClient := newClient(t)
	resp, err := adminClient.PostForm(ts.URL+"/setup", url.Values{
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = adminClient.Get(ts.URL + "/admin/users")
	if err != nil {
		t.Fatalf("GET /admin/users: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	csrf := extractCSRF(t, string(bodyBytes))

	// 2nd slot succeeds
	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {csrf},
		"email":      {"second@example.com"},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("invite 2nd: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 inviting 2nd user under MAX_USERS=2, got %d", resp.StatusCode)
	}

	// 3rd slot fails with 422
	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {csrf},
		"email":      {"third@example.com"},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("invite 3rd: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 inviting 3rd user under MAX_USERS=2, got %d", resp.StatusCode)
	}
}

func TestRolesSharingAdminViewsAndSelfDelete(t *testing.T) {
	srv, ts := newTestApp(t, nil)
	adminClient := newClient(t)

	// Setup initial admin
	resp, err := adminClient.PostForm(ts.URL+"/setup", url.Values{
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = adminClient.Get(ts.URL + "/admin/users")
	if err != nil {
		t.Fatalf("GET /admin/users: %v", err)
	}
	usersBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	adminCSRF := extractCSRF(t, string(usersBytes))

	// Last-admin guard: cannot demote or self-delete sole admin
	adminUser, _ := srv.DB.GetUserByEmail("admin@example.com")
	resp, err = adminClient.PostForm(ts.URL+fmt.Sprintf("/admin/users/%d/role", adminUser.ID), url.Values{
		"csrf_token": {adminCSRF},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("demote last admin: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 demoting last admin, got %d", resp.StatusCode)
	}

	resp, err = adminClient.Get(ts.URL + "/account")
	if err != nil {
		t.Fatalf("GET /account last admin: %v", err)
	}
	accBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(accBytes), "You are the only admin. Promote another user to admin before deleting your account.") {
		t.Fatalf("expected last-admin notice on /account")
	}

	resp, err = adminClient.PostForm(ts.URL+"/account/delete", url.Values{
		"csrf_token":     {adminCSRF},
		"confirm_delete": {"1"},
	})
	if err != nil {
		t.Fatalf("POST /account/delete last admin: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 deleting last admin, got %d", resp.StatusCode)
	}

	// Invite Member Alice and Admin-invited Bob (then test promote/demote)
	inviteAndAccept := func(email, role, pw string) (*http.Client, model.User, string) {
		r, err := adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
			"csrf_token": {adminCSRF},
			"email":      {email},
			"role":       {role},
		})
		if err != nil {
			t.Fatalf("invite %s: %v", email, err)
		}
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		tok := regexp.MustCompile(`/invite/([A-Za-z0-9_-]+)`).FindStringSubmatch(string(b))[1]

		c := newClient(t)
		r, err = c.PostForm(ts.URL+"/invite/"+tok, url.Values{
			"password":         {pw},
			"confirm_password": {pw},
		})
		if err != nil || r.StatusCode != http.StatusSeeOther {
			t.Fatalf("accept invite %s: err=%v status=%d", email, err, r.StatusCode)
		}
		_ = r.Body.Close()

		r, err = c.Get(ts.URL + "/surveys")
		if err != nil {
			t.Fatalf("GET /surveys %s: %v", email, err)
		}
		dbBytes, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		u, err := srv.DB.GetUserByEmail(email)
		if err != nil {
			t.Fatalf("GetUserByEmail %s: %v", email, err)
		}
		return c, u, extractCSRF(t, string(dbBytes))
	}

	aliceClient, aliceUser, aliceCSRF := inviteAndAccept("alice@example.com", "member", "alicepass123")
	bobClient, bobUser, bobCSRF := inviteAndAccept("bob@example.com", "admin", "bobpass123")

	if !bobUser.IsAdmin() || aliceUser.IsAdmin() {
		t.Fatalf("unexpected roles: alice=%s bob=%s", aliceUser.Role, bobUser.Role)
	}

	// Demote Bob back to member (now allowed because admin@example.com still exists)
	resp, err = adminClient.PostForm(ts.URL+fmt.Sprintf("/admin/users/%d/role", bobUser.ID), url.Values{
		"csrf_token": {adminCSRF},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("demote bob: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 demoting bob, got %d", resp.StatusCode)
	}

	// Admin creates a survey owned by Admin; Alice creates two surveys; Bob creates one survey
	createSurvey := func(c *http.Client, csrf, title string) model.Survey {
		secs := []model.Section{{
			ID:        "s1",
			Title:     "Main",
			Questions: []model.Question{{ID: "q1", Type: model.TypeShortText, Label: "Notes"}},
		}}
		sb, _ := json.Marshal(secs)
		r, err := c.PostForm(ts.URL+"/surveys/new", url.Values{
			"csrf_token":  {csrf},
			"title":       {title},
			"is_active":   {"1"},
			"schema_json": {string(sb)},
		})
		if err != nil || r.StatusCode != http.StatusSeeOther {
			t.Fatalf("create survey %s: err=%v status=%d", title, err, r.StatusCode)
		}
		_ = r.Body.Close()
		idMatch := regexp.MustCompile(`/surveys/(\d+)/edit`).FindStringSubmatch(r.Header.Get("Location"))
		var id int64
		_, _ = fmt.Sscanf(idMatch[1], "%d", &id)
		sv, err := srv.DB.GetSurveyByID(id)
		if err != nil {
			t.Fatalf("GetSurveyByID %d: %v", id, err)
		}
		return sv
	}

	adminSurvey := createSurvey(adminClient, adminCSRF, "Admin Private Survey")
	aliceKeep := createSurvey(aliceClient, aliceCSRF, "Alice Keep Survey")
	aliceDelete := createSurvey(aliceClient, aliceCSRF, "Alice Delete Survey")
	_ = createSurvey(bobClient, bobCSRF, "Bob Member Survey")

	// Access isolation: Bob cannot see or access Alice's surveys before sharing
	for _, path := range []string{
		fmt.Sprintf("/surveys/%d/edit", aliceKeep.ID),
		fmt.Sprintf("/surveys/%d/responses", aliceKeep.ID),
		fmt.Sprintf("/surveys/%d/export.csv", aliceKeep.ID),
	} {
		r, err := bobClient.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s as unshared bob: %v", path, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for unshared bob, got %d", path, r.StatusCode)
		}
	}
	for _, path := range []string{
		fmt.Sprintf("/surveys/%d/toggle", aliceKeep.ID),
		fmt.Sprintf("/surveys/%d/delete", aliceKeep.ID),
	} {
		r, err := bobClient.PostForm(ts.URL+path, url.Values{"csrf_token": {bobCSRF}})
		if err != nil {
			t.Fatalf("POST %s as unshared bob: %v", path, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for unshared bob, got %d", path, r.StatusCode)
		}
	}

	// Share Alice Keep Survey with Bob as responses_only
	resp, err = aliceClient.PostForm(ts.URL+fmt.Sprintf("/surveys/%d/shares", aliceKeep.ID), url.Values{
		"csrf_token": {aliceCSRF},
		"user_id":    {fmt.Sprintf("%d", bobUser.ID)},
		"permission": {"responses_only"},
	})
	if err != nil {
		t.Fatalf("POST share responses_only: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on share, got %d", resp.StatusCode)
	}

	// Bob sees Shared: View Responses badge, can view responses & CSV, gets 403 on edit/toggle/delete/share
	resp, err = bobClient.Get(ts.URL + "/surveys")
	if err != nil {
		t.Fatalf("GET /surveys as bob: %v", err)
	}
	bobDashBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(bobDashBytes), "Shared: View Responses") || strings.Contains(string(bobDashBytes), "Admin Private Survey") {
		t.Fatalf("unexpected bob dashboard visibility")
	}

	for _, okPath := range []string{
		fmt.Sprintf("/surveys/%d/responses", aliceKeep.ID),
		fmt.Sprintf("/surveys/%d/export.csv", aliceKeep.ID),
	} {
		r, err := bobClient.Get(ts.URL + okPath)
		if err != nil {
			t.Fatalf("GET %s responses_only: %v", okPath, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on %s for responses_only share, got %d", okPath, r.StatusCode)
		}
	}
	resp, err = bobClient.Get(ts.URL + fmt.Sprintf("/surveys/%d/edit", aliceKeep.ID))
	if err != nil {
		t.Fatalf("GET edit responses_only: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on edit for responses_only share, got %d", resp.StatusCode)
	}

	// Upgrade Bob share to co_editor -> can edit & toggle, still cannot delete or manage shares
	resp, err = aliceClient.PostForm(ts.URL+fmt.Sprintf("/surveys/%d/shares", aliceKeep.ID), url.Values{
		"csrf_token": {aliceCSRF},
		"user_id":    {fmt.Sprintf("%d", bobUser.ID)},
		"permission": {"co_editor"},
	})
	if err != nil {
		t.Fatalf("POST share co_editor: %v", err)
	}
	_ = resp.Body.Close()

	resp, err = bobClient.Get(ts.URL + fmt.Sprintf("/surveys/%d/edit", aliceKeep.ID))
	if err != nil {
		t.Fatalf("GET edit co_editor: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on edit for co_editor share, got %d", resp.StatusCode)
	}

	resp, err = bobClient.PostForm(ts.URL+fmt.Sprintf("/surveys/%d/toggle", aliceKeep.ID), url.Values{"csrf_token": {bobCSRF}})
	if err != nil {
		t.Fatalf("POST toggle co_editor: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 toggling as co_editor, got %d", resp.StatusCode)
	}

	resp, err = bobClient.PostForm(ts.URL+fmt.Sprintf("/surveys/%d/delete", aliceKeep.ID), url.Values{"csrf_token": {bobCSRF}})
	if err != nil {
		t.Fatalf("POST delete co_editor: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 deleting as co_editor, got %d", resp.StatusCode)
	}

	// Admin views: default "mine" shows Admin Private Survey; "others" sorts owners alphabetically (alice before bob)
	resp, err = adminClient.Get(ts.URL + "/surveys")
	if err != nil {
		t.Fatalf("GET admin /surveys: %v", err)
	}
	adminMineBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(adminMineBytes), adminSurvey.Title) || strings.Contains(string(adminMineBytes), aliceKeep.Title) {
		t.Fatalf("admin default view should only show admin's surveys")
	}

	resp, err = adminClient.Get(ts.URL + "/surveys?tab=others")
	if err != nil {
		t.Fatalf("GET admin others: %v", err)
	}
	adminOthersBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	adminOthersHTML := string(adminOthersBytes)
	alicePos := strings.Index(adminOthersHTML, "alice@example.com")
	bobPos := strings.Index(adminOthersHTML, "bob@example.com")
	if alicePos < 0 || bobPos < 0 || alicePos > bobPos {
		t.Fatalf("expected alphabetical owner grouping (alice@example.com before bob@example.com), alicePos=%d bobPos=%d", alicePos, bobPos)
	}

	// Self-deletion: Alice keeps Alice Keep Survey and deletes Alice Delete Survey
	resp, err = aliceClient.PostForm(ts.URL+"/account/delete", url.Values{
		"csrf_token":                                {aliceCSRF},
		"confirm_delete":                            {"1"},
		fmt.Sprintf("survey_action_%d", aliceKeep.ID):   {"keep"},
		fmt.Sprintf("survey_action_%d", aliceDelete.ID): {"delete"},
	})
	if err != nil {
		t.Fatalf("POST /account/delete: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login?account_deleted=1" {
		t.Fatalf("expected redirect to /login?account_deleted=1, got %d (%s)", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Alice Delete Survey is gone; Alice Keep Survey remains unassigned
	if _, err := srv.DB.GetSurveyByID(aliceDelete.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("expected aliceDelete to be deleted, got err=%v", err)
	}
	keptSv, err := srv.DB.GetSurveyByID(aliceKeep.ID)
	if err != nil || keptSv.OwnerID.Valid {
		t.Fatalf("expected kept survey with OwnerID=NULL, got sv=%+v err=%v", keptSv, err)
	}

	// Admin sees kept survey in Unassigned Surveys on /surveys?tab=others and reassigns it to Bob
	resp, err = adminClient.Get(ts.URL + "/surveys?tab=others")
	if err != nil {
		t.Fatalf("GET admin others after self-delete: %v", err)
	}
	othersAfterBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(othersAfterBytes), "Unassigned Surveys") || !strings.Contains(string(othersAfterBytes), aliceKeep.Title) {
		t.Fatalf("expected kept survey in Unassigned Surveys section")
	}

	resp, err = adminClient.PostForm(ts.URL+fmt.Sprintf("/surveys/%d/owner", aliceKeep.ID), url.Values{
		"csrf_token": {adminCSRF},
		"owner_id":   {fmt.Sprintf("%d", bobUser.ID)},
		"return_to":  {"others"},
	})
	if err != nil {
		t.Fatalf("POST reassign owner: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on reassign owner, got %d", resp.StatusCode)
	}

	reassignedSv, err := srv.DB.GetSurveyByID(aliceKeep.ID)
	if err != nil || !reassignedSv.OwnerID.Valid || reassignedSv.OwnerID.Int64 != bobUser.ID {
		t.Fatalf("expected survey owner_id=%d, got %+v err=%v", bobUser.ID, reassignedSv, err)
	}
}

func TestThemeColorContrastAndCascade(t *testing.T) {
	if fg, _ := config.ComputeThemeContrast("#25eba9"); fg != "#0f172a" {
		t.Fatalf("expected dark foreground #0f172a for #25eba9, got %q", fg)
	}
	if fg, _ := config.ComputeThemeContrast("#2563eb"); fg != "#ffffff" {
		t.Fatalf("expected white foreground #ffffff for #2563eb, got %q", fg)
	}

	_, ts := newTestApp(t, func(cfg *config.Config) {
		cfg.ThemeColor = "#25eba9"
		cfg.ThemeColorFG, cfg.ThemeColorText = config.ComputeThemeContrast("#25eba9")
	})

	client := newClient(t)
	resp, err := client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	body := string(bodyBytes)

	cssIdx := strings.Index(body, "/static/app.css")
	themeIdx := strings.Index(body, "--primary: #25eba9;")
	fgIdx := strings.Index(body, "--primary-fg: #0f172a;")
	if cssIdx < 0 || themeIdx < 0 || fgIdx < 0 {
		t.Fatalf("missing app.css or theme CSS variables in HTML")
	}
	if themeIdx <= cssIdx {
		t.Fatalf("expected inline theme <style> (%d) to come AFTER app.css (%d)", themeIdx, cssIdx)
	}
}

func TestUserDisplayNamesAndSorting(t *testing.T) {
	srv, ts := newTestApp(t, nil)
	adminClient := newClient(t)

	// 1. Setup admin with a full name
	resp, err := adminClient.PostForm(ts.URL+"/setup", url.Values{
		"name":     {"Alex Rivera"},
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	_ = resp.Body.Close()

	// Verify navbar displays the admin's name and keeps email in title attribute
	resp, err = adminClient.Get(ts.URL + "/surveys")
	if err != nil {
		t.Fatalf("GET /surveys: %v", err)
	}
	dashBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	dashHTML := string(dashBytes)
	if !strings.Contains(dashHTML, "Alex Rivera") || !strings.Contains(dashHTML, `title="Alex Rivera (admin@example.com)"`) {
		t.Fatalf("expected navbar to display Alex Rivera, got missing label")
	}

	// 2. Invite user with a name -> pre-filled on GET /invite/{token}, saved on acceptance
	resp, err = adminClient.Get(ts.URL + "/admin/users")
	if err != nil {
		t.Fatalf("GET /admin/users: %v", err)
	}
	usersPageBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	adminCSRF := extractCSRF(t, string(usersPageBytes))

	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {adminCSRF},
		"name":       {"Aaron Alpha"},
		"email":      {"zara@example.com"},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("POST /admin/users/invite (named): %v", err)
	}
	bannerBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	bannerHTML := string(bannerBytes)
	m := regexp.MustCompile(`/invite/([A-Za-z0-9_-]+)`).FindStringSubmatch(bannerHTML)
	if len(m) < 2 {
		t.Fatalf("expected invite token in banner")
	}
	unescapedBanner := html.UnescapeString(bannerHTML)
	if !strings.Contains(unescapedBanner, `"displayName":"Aaron Alpha"`) || !strings.Contains(unescapedBanner, `"initials":"AA"`) {
		t.Fatalf("expected pending invite row to include displayName Aaron Alpha and initials AA")
	}

	zaraClient := newClient(t)
	resp, err = zaraClient.Get(ts.URL + "/invite/" + m[1])
	if err != nil {
		t.Fatalf("GET /invite/token: %v", err)
	}
	inviteFormBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(inviteFormBytes), `value="Aaron Alpha"`) {
		t.Fatalf("expected /invite/token form to pre-fill Aaron Alpha")
	}

	resp, err = zaraClient.PostForm(ts.URL+"/invite/"+m[1], url.Values{
		"name":             {"Aaron Alpha"},
		"password":         {"secret1234"},
		"confirm_password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("POST /invite/token: %v", err)
	}
	_ = resp.Body.Close()

	// 3. Invite second user with blank name -> falls back to email everywhere
	resp, err = adminClient.PostForm(ts.URL+"/admin/users/invite", url.Values{
		"csrf_token": {adminCSRF},
		"email":      {"mike@example.com"},
		"role":       {"member"},
	})
	if err != nil {
		t.Fatalf("POST /admin/users/invite (unnamed): %v", err)
	}
	banner2Bytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	m2 := regexp.MustCompile(`/invite/([A-Za-z0-9_-]+)`).FindStringSubmatch(string(banner2Bytes))
	if len(m2) < 2 {
		t.Fatalf("expected second invite token")
	}
	mikeClient := newClient(t)
	resp, err = mikeClient.PostForm(ts.URL+"/invite/"+m2[1], url.Values{
		"password":         {"secret1234"},
		"confirm_password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("POST /invite/token (unnamed): %v", err)
	}
	_ = resp.Body.Close()

	// Create one survey each for Aaron Alpha (zara@example.com) and mike@example.com (no name)
	zaraUser, err := srv.DB.GetUserByEmail("zara@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail zara: %v", err)
	}
	mikeUser, err := srv.DB.GetUserByEmail("mike@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail mike: %v", err)
	}
	if zaraUser.DisplayName() != "Aaron Alpha" || mikeUser.DisplayName() != "mike@example.com" {
		t.Fatalf("unexpected DisplayName values: zara=%q mike=%q", zaraUser.DisplayName(), mikeUser.DisplayName())
	}

	if _, err := srv.DB.CreateSurvey("Zara Survey", "", true, "[]", zaraUser.ID); err != nil {
		t.Fatalf("CreateSurvey zara: %v", err)
	}
	if _, err := srv.DB.CreateSurvey("Mike Survey", "", true, "[]", mikeUser.ID); err != nil {
		t.Fatalf("CreateSurvey mike: %v", err)
	}

	// Verify /surveys?tab=others sorts by display name ("Aaron Alpha" before "mike@example.com", even though "zara@" > "mike@")
	resp, err = adminClient.Get(ts.URL + "/surveys?tab=others")
	if err != nil {
		t.Fatalf("GET /surveys?tab=others: %v", err)
	}
	othersBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	othersHTML := string(othersBytes)
	aaronIdx := strings.Index(othersHTML, "Aaron Alpha")
	mikeIdx := strings.Index(othersHTML, "mike@example.com")
	if aaronIdx < 0 || mikeIdx < 0 || aaronIdx >= mikeIdx {
		t.Fatalf("expected Aaron Alpha (%d) before mike@example.com (%d) in Other Users' Surveys", aaronIdx, mikeIdx)
	}

	// 4. Test self-service display name update via POST /account/profile
	resp, err = mikeClient.Get(ts.URL + "/account")
	if err != nil {
		t.Fatalf("GET /account (mike): %v", err)
	}
	mikeAccBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	mikeCSRF := extractCSRF(t, string(mikeAccBytes))

	resp, err = mikeClient.PostForm(ts.URL+"/account/profile", url.Values{
		"csrf_token": {mikeCSRF},
		"name":       {"Michael Beta"},
	})
	if err != nil {
		t.Fatalf("POST /account/profile: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on profile save, got %d", resp.StatusCode)
	}

	updatedMike, err := srv.DB.GetUserByID(mikeUser.ID)
	if err != nil || updatedMike.Name != "Michael Beta" {
		t.Fatalf("expected Michael Beta after self update, got %+v err=%v", updatedMike, err)
	}

	// 5. Test admin Edit Name endpoint via POST /admin/users/{id}/name
	resp, err = adminClient.PostForm(fmt.Sprintf("%s/admin/users/%d/name", ts.URL, zaraUser.ID), url.Values{
		"csrf_token": {adminCSRF},
		"name":       {"Zara Updated"},
	})
	if err != nil {
		t.Fatalf("POST /admin/users/{id}/name: %v", err)
	}
	_ = resp.Body.Close()

	updatedZara, err := srv.DB.GetUserByID(zaraUser.ID)
	if err != nil || updatedZara.Name != "Zara Updated" {
		t.Fatalf("expected Zara Updated after admin update, got %+v err=%v", updatedZara, err)
	}

	// Now "Michael Beta" must sort before "Zara Updated" in /surveys?tab=others
	resp, err = adminClient.Get(ts.URL + "/surveys?tab=others")
	if err != nil {
		t.Fatalf("GET /surveys?tab=others after rename: %v", err)
	}
	others2Bytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	others2HTML := string(others2Bytes)
	mBetaIdx := strings.Index(others2HTML, "Michael Beta")
	zUpdIdx := strings.Index(others2HTML, "Zara Updated")
	if mBetaIdx < 0 || zUpdIdx < 0 || mBetaIdx >= zUpdIdx {
		t.Fatalf("expected Michael Beta (%d) before Zara Updated (%d) after rename", mBetaIdx, zUpdIdx)
	}
}

func TestSecurityHardening(t *testing.T) {
	// 1. BRAND_ICON rejects non-image extensions
	badPath := filepath.Join(t.TempDir(), "not-an-image.db")
	if err := os.WriteFile(badPath, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write bad icon: %v", err)
	}
	t.Setenv("BRAND_ICON", badPath)
	badCfg := config.Load()
	if badCfg.BrandIconFile != "" || badCfg.BrandIconURL != "" {
		t.Fatalf("expected non-image BRAND_ICON to be rejected, got file=%q url=%q", badCfg.BrandIconFile, badCfg.BrandIconURL)
	}
	t.Setenv("BRAND_ICON", "")

	// Valid SVG BRAND_ICON serves with image/svg+xml + strict SVG CSP
	svgPath := filepath.Join(t.TempDir(), "icon.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"></svg>`), 0o644); err != nil {
		t.Fatalf("write svg icon: %v", err)
	}
	srv, ts := newTestApp(t, func(cfg *config.Config) {
		cfg.BrandIconFile = svgPath
		cfg.BrandIconURL = "/brand-icon"
	})

	client := newClient(t)

	// 2. Security headers & CSP on GET /setup and GET /brand-icon
	resp, err := client.Get(ts.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing DENY frame header")
	}
	if resp.Header.Get("Referrer-Policy") != "strict-origin-when-cross-origin" {
		t.Fatalf("unexpected Referrer-Policy: %q", resp.Header.Get("Referrer-Policy"))
	}
	if resp.Header.Get("Permissions-Policy") == "" {
		t.Fatalf("missing Permissions-Policy header")
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "'sha256-47Y7xRUIVXITmosjladRK60OPYEE3BWeBiiCmfU0d8s='") {
		t.Fatalf("expected CSP script-src hash, got %q", csp)
	}

	resp, err = client.Get(ts.URL + "/brand-icon")
	if err != nil {
		t.Fatalf("GET /brand-icon: %v", err)
	}
	_ = resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Fatalf("expected image/svg+xml, got %q", ct)
	}
	if svgCSP := resp.Header.Get("Content-Security-Policy"); !strings.Contains(svgCSP, "default-src 'none'") {
		t.Fatalf("expected SVG CSP default-src 'none', got %q", svgCSP)
	}

	// Setup initial admin
	resp, err = client.PostForm(ts.URL+"/setup", url.Values{
		"name":     {"Admin"},
		"email":    {"admin@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("POST /setup: %v", err)
	}
	_ = resp.Body.Close()

	// Create a member with responses_only access + an admin survey
	adminUser, _ := srv.DB.GetUserByEmail("admin@example.com")
	memberUser, err := srv.DB.CreateUser("viewer@example.com", "Viewer", adminUser.PasswordHash, model.RoleMember)
	if err != nil {
		t.Fatalf("CreateUser viewer: %v", err)
	}

	// Create survey with a short text question
	resp, err = client.Get(ts.URL + "/surveys/new")
	if err != nil {
		t.Fatalf("GET /surveys/new: %v", err)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on authenticated response, got %q", resp.Header.Get("Cache-Control"))
	}
	newPageBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	adminCSRF := extractCSRF(t, string(newPageBytes))

	schemaJSON := `[{"id":"sec1","title":"Main","questions":[{"id":"q1","type":"short_text","label":"=CMD|Title","required":true}]}]`
	resp, err = client.PostForm(ts.URL+"/surveys/new", url.Values{
		"csrf_token":  {adminCSRF},
		"title":       {"Security Test Survey"},
		"is_active":   {"1"},
		"schema_json": {schemaJSON},
	})
	if err != nil {
		t.Fatalf("POST /surveys/new: %v", err)
	}
	_ = resp.Body.Close()

	surveys, _ := srv.DB.ListOwnedSurveys(adminUser.ID)
	if len(surveys) != 1 {
		t.Fatalf("expected 1 survey, got %d", len(surveys))
	}
	sv := surveys[0]
	if err := srv.DB.UpsertSurveyShare(sv.ID, memberUser.ID, model.PermResponsesOnly); err != nil {
		t.Fatalf("UpsertSurveyShare: %v", err)
	}

	// 3. Cross-origin Origin check rejects POST /login and authenticated POSTs
	badOriginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/surveys/new", strings.NewReader(url.Values{
		"csrf_token":  {adminCSRF},
		"title":       {"CSRF Test"},
		"schema_json": {schemaJSON},
	}.Encode()))
	badOriginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badOriginReq.Header.Set("Origin", "https://evil.example")
	resp, err = client.Do(badOriginReq)
	if err != nil {
		t.Fatalf("bad origin POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin authenticated POST, got %d", resp.StatusCode)
	}

	// 4. X-Forwarded-Proto: https sets Secure: true cookie on login
	viewerClient := newClient(t)
	loginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/login", strings.NewReader(url.Values{
		"email":    {"viewer@example.com"},
		"password": {"secret1234"},
	}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("X-Forwarded-Proto", "https, http")
	resp, err = viewerClient.Do(loginReq)
	if err != nil {
		t.Fatalf("HTTPS login: %v", err)
	}
	_ = resp.Body.Close()
	foundSecureCookie := false
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName && c.Secure && c.HttpOnly {
			foundSecureCookie = true
		}
	}
	if !foundSecureCookie {
		t.Fatalf("expected Secure & HttpOnly session cookie when X-Forwarded-Proto=https")
	}

	// Re-login viewer over HTTP test server so cookiejar sends cookie over http://
	resp, err = viewerClient.PostForm(ts.URL+"/login", url.Values{
		"email":    {"viewer@example.com"},
		"password": {"secret1234"},
	})
	if err != nil {
		t.Fatalf("viewer login: %v", err)
	}
	_ = resp.Body.Close()
	resp, err = viewerClient.Get(ts.URL + "/surveys")
	if err != nil {
		t.Fatalf("viewer GET /surveys: %v", err)
	}
	viewerDashBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	viewerCSRF := extractCSRF(t, string(viewerDashBytes))

	// 5. responses_only viewer cannot edit, toggle, delete, share, or access /admin/*
	for _, tc := range []struct {
		path string
		vals url.Values
	}{
		{fmt.Sprintf("/surveys/%d/edit", sv.ID), url.Values{"csrf_token": {viewerCSRF}, "title": {"Hacked"}, "schema_json": {schemaJSON}}},
		{fmt.Sprintf("/surveys/%d/toggle", sv.ID), url.Values{"csrf_token": {viewerCSRF}}},
		{fmt.Sprintf("/surveys/%d/delete", sv.ID), url.Values{"csrf_token": {viewerCSRF}}},
		{fmt.Sprintf("/surveys/%d/shares", sv.ID), url.Values{"csrf_token": {viewerCSRF}, "user_id": {"1"}, "permission": {"co_editor"}}},
	} {
		r, err := viewerClient.PostForm(ts.URL+tc.path, tc.vals)
		if err != nil {
			t.Fatalf("POST %s: %v", tc.path, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for responses_only user, got %d", tc.path, r.StatusCode)
		}
	}
	for _, adminPath := range []string{"/admin/users", "/admin/settings"} {
		r, err := viewerClient.Get(ts.URL + adminPath)
		if err != nil {
			t.Fatalf("GET %s: %v", adminPath, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 on %s for non-admin, got %d", adminPath, r.StatusCode)
		}
	}

	// 6. Public submission length limit (>1000 chars) & CSV formula injection protection
	pubClient := newClient(t)
	tooLong := strings.Repeat("a", 1001)
	resp, err = pubClient.PostForm(ts.URL+"/s/"+sv.Slug, url.Values{"q_q1": {tooLong}})
	if err != nil {
		t.Fatalf("oversized public POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on >1000 char short text, got %d", resp.StatusCode)
	}

	if sanitizeCSVCell("\t=1") != "'\t=1" || sanitizeCSVCell("\r=1") != "'\r=1" {
		t.Fatalf("expected sanitizeCSVCell to escape leading tab and CR")
	}

	formulaPayloads := []string{"=SUM(A1:A2)", "+cmd|' /C calc'!A0", "-1+1", "@SUM(1,2)"}
	for _, fp := range formulaPayloads {
		r, err := pubClient.PostForm(ts.URL+"/s/"+sv.Slug, url.Values{"q_q1": {fp}})
		if err != nil {
			t.Fatalf("formula public POST: %v", err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusSeeOther {
			t.Fatalf("expected 303 redirect on valid submission %q, got %d", fp, r.StatusCode)
		}
	}

	resp, err = client.Get(fmt.Sprintf("%s/surveys/%d/export.csv", ts.URL, sv.ID))
	if err != nil {
		t.Fatalf("GET export.csv: %v", err)
	}
	records, err := csv.NewReader(resp.Body).ReadAll()
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(records) != 1+len(formulaPayloads) {
		t.Fatalf("expected %d CSV rows, got %d", 1+len(formulaPayloads), len(records))
	}
	if records[0][2] != "'=CMD|Title" {
		t.Fatalf("expected escaped CSV header '=CMD|Title, got %q", records[0][2])
	}
	for i, fp := range formulaPayloads {
		got := records[1+i][2]
		if got != "'"+fp {
			t.Fatalf("expected formula-escaped CSV cell %q, got %q", "'"+fp, got)
		}
	}

	// 7. Public survey rate limiting returns 429 + Retry-After after 30 req/min burst
	gotPublic429 := false
	for i := 0; i < 32; i++ {
		r, err := pubClient.PostForm(ts.URL+"/s/"+sv.Slug, url.Values{"q_q1": {"ok"}})
		if err != nil {
			t.Fatalf("public burst %d: %v", i, err)
		}
		_ = r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests {
			if r.Header.Get("Retry-After") == "" {
				t.Fatalf("expected Retry-After header on public 429 response")
			}
			gotPublic429 = true
			break
		}
	}
	if !gotPublic429 {
		t.Fatalf("expected 429 Too Many Requests after exceeding POST /s/{slug} rate limit")
	}

	// 8. Closed survey rejects POST with 410 Gone
	resp, err = client.PostForm(fmt.Sprintf("%s/surveys/%d/toggle", ts.URL, sv.ID), url.Values{"csrf_token": {adminCSRF}})
	if err != nil {
		t.Fatalf("toggle closed: %v", err)
	}
	_ = resp.Body.Close()

	// Test closed submission from a separate IP via X-Forwarded-For so rate limiter doesn't mask 410
	closedReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/s/"+sv.Slug, strings.NewReader(url.Values{"q_q1": {"after close"}}.Encode()))
	closedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	closedReq.Header.Set("X-Forwarded-For", "203.0.113.50")
	resp, err = pubClient.Do(closedReq)
	if err != nil {
		t.Fatalf("POST closed survey: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 Gone when submitting closed survey, got %d", resp.StatusCode)
	}

	// 9. Rate limiting returns 429 + Retry-After after burst on POST /login
	evilClient := newClient(t)
	evilOriginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/login", strings.NewReader(url.Values{
		"email":    {"admin@example.com"},
		"password": {"wrong"},
	}.Encode()))
	evilOriginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	evilOriginReq.Header.Set("Origin", "https://evil.example")
	resp, err = evilClient.Do(evilOriginReq)
	if err != nil {
		t.Fatalf("cross-origin login: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin login, got %d", resp.StatusCode)
	}

	got429 := false
	for i := 0; i < 12; i++ {
		r, err := evilClient.PostForm(ts.URL+"/login", url.Values{
			"email":    {"admin@example.com"},
			"password": {"wrongpassword"},
		})
		if err != nil {
			t.Fatalf("login burst %d: %v", i, err)
		}
		_ = r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests {
			if r.Header.Get("Retry-After") == "" {
				t.Fatalf("expected Retry-After header on 429 response")
			}
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatalf("expected 429 Too Many Requests after exceeding POST /login rate limit")
	}
}
