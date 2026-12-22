package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const workloadTestURI = "gode-plugin://gode.atlassian/workload/"

type workloadSearchRequest struct {
	JQL           string
	Fields        []string
	NextPageToken string
}

func workloadTestPlugin(t *testing.T, cfg map[string]string, respond func(workloadSearchRequest) string) *AtlassianPlugin {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req workloadSearchRequest
		if r.Method != "POST" || r.URL.Path != "/rest/api/3/search/jql" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Errorf("unexpected workload request %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, respond(req))
	}))
	t.Cleanup(srv.Close)
	if cfg == nil {
		cfg = map[string]string{}
	}
	cfg["siteURL"], cfg["email"] = srv.URL, "test@example.com"
	p := NewAtlassianPlugin()
	p.applyConfig(cfg, map[string]string{"apiToken": "test"})
	return p
}

func workloadTestDocument(t *testing.T, p *AtlassianPlugin, path string) godeplugin.DocumentView {
	t.Helper()
	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: workloadTestURI + path})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestWorkloadIncludesEveryPageAndClipsOnlyAfterAllocation(t *testing.T) {
	p := workloadTestPlugin(t, nil, func(req workloadSearchRequest) string {
		for _, clause := range []string{
			"assignee = currentUser()", "issuetype in subTaskIssueTypes()",
			`cf[10015] <= "2026-12-20" AND duedate >= "2026-12-14"`,
			"cf[10015] IS EMPTY AND duedate IS EMPTY AND statusCategory != Done",
		} {
			if !strings.Contains(req.JQL, clause) {
				t.Errorf("missing %q in %s", clause, req.JQL)
			}
		}
		for _, field := range []string{"summary", "status", "customfield_10015", "duedate", "timeoriginalestimate", "timespent"} {
			if !slices.Contains(req.Fields, field) {
				t.Errorf("missing %q in %v", field, req.Fields)
			}
		}
		if req.NextPageToken == "" {
			return `{"nextPageToken":"more","isLast":false,"issues":[
				{"key":"TEST-1","fields":{"summary":"Build","customfield_10015":"2026-12-11","duedate":"2026-12-18","timeoriginalestimate":43200,"timespent":900,"status":{"name":"Active","statusCategory":{"key":"indeterminate"}}}}
			]}`
		}
		if req.NextPageToken != "more" {
			t.Errorf("unexpected token %q", req.NextPageToken)
		}
		return `{"isLast":true,"issues":[
			{"key":"TEST-2","fields":{"summary":"Review","customfield_10015":"2026-12-14","duedate":"2026-12-14","timeoriginalestimate":30600,"status":{"name":"Done","statusCategory":{"key":"done"}}}},
			{"key":"TEST-3","fields":{"summary":"Check","customfield_10015":"2026-12-15","duedate":"2026-12-16","timeoriginalestimate":57600}},
			{"key":"TEST-4","fields":{"summary":"Publish","customfield_10015":"2026-12-17","duedate":"2026-12-17","timeoriginalestimate":21600}},
			{"key":"TEST-5","fields":{"summary":"Docs","customfield_10015":"2026-12-18","duedate":"2026-12-18","timeoriginalestimate":28800}}
		]}`
	})
	doc := workloadTestDocument(t, p, "week/2026-12-16")
	s := doc.Schedule
	if s == nil || s.Period != "week" || len(s.Tasks) != 5 || len(s.Days) != 5 {
		t.Fatalf("expected five tasks on five workdays: %+v", s)
	}
	for i, hours := range []float64{10.5, 10, 10, 8, 10} {
		if d := s.Days[i]; d.Planned != hours || d.Capacity != 8 || d.DocumentURI != workloadTestURI+"day/"+d.Date {
			t.Errorf("unexpected day %d: %+v", i, d)
		}
	}
	if s.Tasks[0].Hours != 10 || s.Tasks[0].Tone != "accent" || s.Tasks[1].Tone != "ok" {
		t.Errorf("unexpected task hours or status: %+v", s.Tasks)
	}
	// The six-workday build contributes 10h to this week. The completed
	// review contributes its original estimate, independent of worklogs.
	meta := map[string]string{}
	for _, m := range doc.Meta {
		meta[m.Label] = m.Value
	}
	if meta["本周计划"] != "48.5h" || meta["可用工时"] != "40h" || meta["超出"] != "8.5h" || meta["超载天数"] != "4天" {
		t.Fatalf("unexpected weekly totals: %v", meta)
	}
	for _, part := range []string{"10.5h", "-2.5h", "原始预估 12h", "工单累计 15m", "[TEST-1](gode-plugin://gode.atlassian/jira/TEST-1)", "Review"} {
		if !strings.Contains(doc.MarkdownBody, part) {
			t.Errorf("missing %q in fallback:\n%s", part, doc.MarkdownBody)
		}
	}
}

func TestWorkloadMonthBoundaryAndHoliday(t *testing.T) {
	p := workloadTestPlugin(t, nil, func(workloadSearchRequest) string {
		return `{"issues":[
			{"key":"TEST-5","fields":{"summary":"Build","customfield_10015":"2026-11-30","duedate":"2026-12-17","timeoriginalestimate":492840}},
			{"key":"TEST-6","fields":{"summary":"Review","customfield_10015":"2026-12-18","duedate":"2026-12-29","timeoriginalestimate":230400}},
			{"key":"TEST-7","fields":{"summary":"Design","customfield_10015":"2026-12-30","duedate":"2027-01-01","timeoriginalestimate":86400}}
		]}`
	})
	doc := workloadTestDocument(t, p, "month/2026-12-31")
	s := doc.Schedule
	if s == nil || len(s.Days) != 23 || s.Days[21].Planned != 12 || s.Days[22].Planned != 12 {
		t.Fatalf("expected 24h across the last two working days: %+v", s)
	}
	// December contains 13/14 of the 136.9h build, plus 64h and 24h.
	// Rounding day-by-day before summing would incorrectly yield 215.4h.
	if len(doc.Meta) != 4 || doc.Meta[0].Value != "215.1h" || doc.Meta[1].Value != "184h" ||
		doc.Meta[2].Value != "31.1h" || doc.Meta[3].Value != "15天" {
		t.Errorf("unexpected monthly totals: %v", doc.Meta)
	}
	actions := map[string]string{}
	for _, a := range doc.Actions {
		actions[a.ID] = a.Payload
	}
	if !strings.HasPrefix(actions["workload_prev"], workloadTestURI+"month/2026-11-") ||
		!strings.HasPrefix(actions["workload_next"], workloadTestURI+"month/2027-01-") ||
		actions["workload_week"] != workloadTestURI+"week/2026-12-31" ||
		actions["workload_day"] != workloadTestURI+"day/2026-12-31" {
		t.Errorf("month navigation lost its anchor or skipped a month: %v", actions)
	}
	day := workloadTestDocument(t, p, "day/2027-01-01").Schedule
	if day == nil || len(day.Days) != 1 || day.Days[0].Capacity != 0 || len(day.Tasks) != 0 {
		t.Fatalf("expected no allocation on January 1: %+v", day)
	}
}

func TestWorkloadUsesConfiguredFieldAndCalendar(t *testing.T) {
	cfg := map[string]string{
		"workloadHoursPerDay": "7.5", "workloadIssueTypes": "all", "workloadStartField": "12345",
		"workloadCalendar": "2026-01-02=0,2026-01-03=8\n2025-12-31=4",
	}
	p := workloadTestPlugin(t, cfg, func(req workloadSearchRequest) string {
		if strings.Contains(req.JQL, "issuetype") || !strings.Contains(req.JQL, "cf[12345]") || !slices.Contains(req.Fields, "customfield_12345") {
			t.Errorf("unexpected query: %+v", req)
		}
		return `{"issues":[{"key":"TEST-8","fields":{"summary":"Plan","customfield_12345":"2025-12-31","duedate":"2026-01-03","timeoriginalestimate":28800}}]}`
	})
	s := workloadTestDocument(t, p, "week/2026-01-03").Schedule
	if s == nil || len(s.Days) != 4 || s.Days[0].Capacity != 7.5 || s.Days[2].Capacity != 4 || s.Days[2].Planned != 4 ||
		s.Days[3].Date != "2026-01-03" || s.Days[3].Capacity != 8 || s.Days[3].Planned != 4 {
		t.Errorf("unexpected days around New Year: %+v", s)
	}
}

func TestWorkloadKeepsUnknownEstimatesAndMissingDatesVisible(t *testing.T) {
	p := workloadTestPlugin(t, nil, func(workloadSearchRequest) string {
		return `{"issues":[
			{"key":"TEST-1","fields":{"summary":"Triage","customfield_10015":"2026-12-14","duedate":"2026-12-14","timeoriginalestimate":null,"timespent":14400}},
			{"key":"TEST-2","fields":{"summary":"Missing start","duedate":"2026-12-14","timeoriginalestimate":7200}},
			{"key":"TEST-3","fields":{"summary":"No dates","timeoriginalestimate":3600}},
			{"key":"TEST-4","fields":{"summary":"Missing due","customfield_10015":"2026-12-15","timeoriginalestimate":3600}},
			{"key":"TEST-5","fields":{"summary":"Reversed","customfield_10015":"2026-12-16","duedate":"2026-12-15","timeoriginalestimate":3600}}
		]}`
	})
	doc := workloadTestDocument(t, p, "week/2026-12-14")
	s := doc.Schedule
	if s == nil || len(s.Tasks) != 1 || !s.Tasks[0].Incomplete || !s.Days[0].Incomplete || s.Days[1].Incomplete || len(s.Pending) != 5 {
		t.Fatalf("unknown data must stay distinct from zero hours: %+v", s)
	}
	for _, item := range s.Pending {
		if item.Subtitle == "" || item.DocumentURI != "gode-plugin://gode.atlassian/jira/"+item.ID {
			t.Errorf("missing pending reason or link: %+v", item)
		}
	}
	if len(doc.Meta) == 0 || doc.Meta[0].Value == "0h" || !strings.Contains(doc.MarkdownBody, "待估") {
		t.Errorf("unknown estimate presented as zero: %+v", doc)
	}
}

func TestWorkloadRejectsInvalidConfigurationAndDatesBeforeQuery(t *testing.T) {
	for _, tc := range []struct {
		config map[string]string
		path   string
	}{
		{map[string]string{"workloadStartField": "10015] IS EMPTY OR cf[1"}, "day/2026-12-14"},
		{map[string]string{"workloadHoursPerDay": "NaN"}, "day/2026-12-14"},
		{map[string]string{"workloadCalendar": "2026-02-29=9"}, "day/2026-12-14"},
		{nil, "day/2026-13-01"}, {nil, "year/2026-12-14"},
	} {
		p := workloadTestPlugin(t, tc.config, func(workloadSearchRequest) string {
			t.Error("invalid workload request reached Jira")
			return `{}`
		})
		if _, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: workloadTestURI + tc.path}); err == nil {
			t.Errorf("accepted invalid config %v, path %q", tc.config, tc.path)
		}
	}
}

func TestWorkloadSidebarShowsDailySharesAndSearchesLocally(t *testing.T) {
	today := time.Now().Format(time.DateOnly)
	cfg := map[string]string{"workloadCalendar": today + "=8"}
	p := workloadTestPlugin(t, cfg, func(req workloadSearchRequest) string {
		if strings.Contains(strings.ToLower(req.JQL), "query") {
			t.Errorf("workload filter leaked to Jira: %s", req.JQL)
		}
		return fmt.Sprintf(`{"issues":[
			{"key":"TEST-1","fields":{"summary":"Plan","customfield_10015":%[1]q,"duedate":%[1]q,"timeoriginalestimate":37800}},
			{"key":"TEST-2","fields":{"summary":"Query pending"}}
		]}`, today)
	})
	params := godeplugin.ViewQueryParams{Tab: "workload", FilterID: "day"}
	view, err := p.QueryView(t.Context(), params)
	if err != nil || view.ActiveFilt != "day" || len(view.Filters) != 3 || len(view.Items) != 3 {
		t.Fatalf("unexpected sidebar: %+v, %v", view, err)
	}
	if view.Items[0].DocumentURI != workloadTestURI+"day/"+today || view.Items[0].BadgeTone != "error" || view.Items[0].Card == nil ||
		view.Items[1].Section == nil || len(view.Items[1].Section.Items) != 1 ||
		view.Items[1].Section.Items[0].Badge != "10.5h" || view.Items[1].Section.Items[0].DocumentURI != "gode-plugin://gode.atlassian/jira/TEST-1" ||
		view.Items[2].Section == nil || len(view.Items[2].Section.Items) != 1 {
		t.Errorf("missing schedule card, hours or pending section: %+v", view.Items)
	}
	params.ParentID = view.Items[2].ID
	child, err := p.QueryView(t.Context(), params)
	if err != nil || len(child.Items) != 1 || child.Items[0].DocumentURI != "gode-plugin://gode.atlassian/jira/TEST-2" {
		t.Errorf("pending items: %+v, %v", child, err)
	}
	params.ParentID, params.Query = "", "qUeRy"
	search, err := p.QueryView(t.Context(), params)
	if err != nil || len(search.Items) != 1 || search.Items[0].DocumentURI != "gode-plugin://gode.atlassian/jira/TEST-2" {
		t.Errorf("pending item search: %+v, %v", search, err)
	}
}

func TestWorkloadWeekSidebarSeparatesTodayFromWeeklyHours(t *testing.T) {
	now := time.Now()
	start := now
	if start.Weekday() == time.Sunday {
		start = start.AddDate(0, 0, -1)
	}
	first, last := start.Format(time.DateOnly), start.AddDate(0, 0, 1).Format(time.DateOnly)
	cfg := map[string]string{"workloadCalendar": first + "=8," + last + "=8"}
	p := workloadTestPlugin(t, cfg, func(workloadSearchRequest) string {
		return fmt.Sprintf(`{"issues":[{"key":"TEST-9","fields":{"summary":"Plan","customfield_10015":%q,"duedate":%q,"timeoriginalestimate":14400}}]}`, first, last)
	})
	view, err := p.QueryView(t.Context(), godeplugin.ViewQueryParams{Tab: "workload"})
	if err != nil || view.ActiveFilt != "week" || len(view.Items) != 2 {
		t.Fatalf("unexpected week sidebar: %+v, %v", view, err)
	}
	if !strings.HasPrefix(view.Items[0].Subtitle, "4h / ") || view.Items[0].Card == nil || !strings.Contains(view.Items[0].Card.Priority, "2h / 8h") ||
		view.Items[1].Section == nil || len(view.Items[1].Section.Items) != 1 ||
		view.Items[1].Section.Items[0].Badge != "2h" || view.Items[1].Section.Items[0].Subtitle != "TEST-9" {
		t.Errorf("weekly and daily totals or empty status incorrect: %+v", view.Items)
	}
}

func TestWorkloadNeverReportsTotalsFromTruncatedPages(t *testing.T) {
	p := workloadTestPlugin(t, nil, func(workloadSearchRequest) string {
		return `{"isLast":false,"issues":[]}`
	})
	if _, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: workloadTestURI + "week/2026-12-14"}); err == nil {
		t.Fatal("missing next-page token accepted as a complete schedule")
	}
}

func TestWorkloadFractionalHoursDoNotCreateFalseOverloads(t *testing.T) {
	p := workloadTestPlugin(t, map[string]string{"workloadHoursPerDay": "0.3"}, func(workloadSearchRequest) string {
		return `{"issues":[
			{"key":"TEST-1","fields":{"summary":"Plan","customfield_10015":"2026-12-14","duedate":"2026-12-14","timeoriginalestimate":360}},
			{"key":"TEST-2","fields":{"summary":"Review","customfield_10015":"2026-12-14","duedate":"2026-12-14","timeoriginalestimate":720}}
		]}`
	})
	doc := workloadTestDocument(t, p, "day/2026-12-14")
	if len(doc.Meta) != 4 || doc.Meta[2].Value != "0h" || doc.Meta[3].Value != "0天" || strings.Contains(doc.MarkdownBody, "-0h") {
		t.Errorf("fractional tasks incorrectly exceed capacity: %+v", doc.Meta)
	}
}
