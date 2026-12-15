package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func timeTestClient(t *testing.T, handler http.HandlerFunc) *CloudClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewCloudClient(srv.URL, "test@example.invalid", "mock")
}

func TestLogTimeFromJiraIssue(t *testing.T) {
	var reads, writes atomic.Int32
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/QA-42":
			reads.Add(1)
			fmt.Fprint(w, `{"key":"QA-42","fields":{"summary":"Review","timetracking":{"originalEstimate":"4h","remainingEstimate":"4h"}}}`)
		case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/QA-42/remotelink":
			fmt.Fprint(w, `[{"object":{"title":"技术方案","url":"https://example.atlassian.net/wiki/spaces/Q/pages/82/Plan"}}]`)
		case r.Method == "POST" && r.URL.Path == "/rest/api/3/issue/QA-42/worklog":
			writes.Add(1)
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["timeSpent"] != "45m" || r.URL.Query().Get("adjustEstimate") != "auto" {
				t.Errorf("unexpected entry %v: %v", body, err)
			}
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	uri := pluginRoot + "jira/QA-42"
	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: uri})
	if err != nil {
		t.Fatal(err)
	}
	action := slices.IndexFunc(doc.Actions, func(b godeplugin.ActionButton) bool { return b.ID == "time_log" && b.Label == "登记工时" })
	if action < 0 {
		t.Fatal("missing direct worklog action on issue")
	}
	button := doc.Actions[action]
	data, _ := json.Marshal(doc.Details)
	if !strings.Contains(string(data), `"progressActionId":"time_log"`) {
		t.Fatalf("progress action missing: %s", data)
	}
	r, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: button.ID, DocumentURI: uri, Payload: button.Payload})
	if err != nil || r.OpenPromptForm == nil || r.OpenPromptForm.DocumentURI != uri || writes.Load() != 0 {
		t.Fatalf("open worklog: %+v %v", r, err)
	}
	values := map[string]string{}
	for _, f := range r.OpenPromptForm.Fields {
		values[f.Key] = f.Default
	}
	if _, hasPicker := values["adjustEstimate"]; hasPicker || values["timeSpent"] != "4h" || reads.Load() != 1 {
		t.Fatalf("expected 4h from the displayed issue without a picker or extra fetch: %v, reads=%d", values, reads.Load())
	}
	values["timeSpent"] = "45m"
	result, err := submitForm(t, p, r.OpenPromptForm, values)
	if err != nil || writes.Load() != 1 || !result.RefreshDocument || !result.RefreshView {
		t.Fatalf("expected one worklog and refresh: %+v, %v", result, err)
	}
	for _, path := range []string{"time/QA-42", "history/QA-42", "workload/"} {
		if !slices.Contains(result.InvalidateDocumentPrefixes, pluginRoot+path) {
			t.Errorf("stale document %s", path)
		}
	}
	for _, id := range []string{"time_estimate_submit", "time_edit_submit", "time_log_submit"} {
		key := "QA-42"
		if id == "time_log_submit" {
			key = "QA-43"
		}
		_, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: id, DocumentURI: uri, Payload: key, FormValues: values})
		if err == nil || writes.Load() != 1 {
			t.Errorf("invalid form allowed: %s %v", id, err)
		}
	}
}

func TestJiraIssueLoadsTimeFields(t *testing.T) {
	cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fields := strings.Split(r.URL.Query().Get("fields"), ",")
		for _, field := range []string{"timetracking", "timeoriginalestimate", "timeestimate", "timespent"} {
			if !slices.Contains(fields, field) {
				t.Errorf("missing %s in Jira fields %v", field, fields)
			}
		}
		fmt.Fprint(w, `{"key":"QA-42","fields":{"timetracking":{"originalEstimate":"1d","remainingEstimateSeconds":0},"timespent":5400}}`)
	})
	issue, err := cl.GetJiraIssue(t.Context(), "QA-42")
	if err != nil {
		t.Fatal(err)
	}
	doc := godeplugin.DocumentView{MarkdownBody: "保留工单描述"}
	addJiraTimeDetails(&doc, issue)
	for _, want := range []string{"原始预估", "1d", "剩余预估", "0m", "已用工时", "1h 30m", "gode-plugin://gode.atlassian/time/QA-42", "gode-plugin://gode.atlassian/history/QA-42", "保留工单描述"} {
		if !strings.Contains(doc.MarkdownBody, want) {
			t.Errorf("missing %q in issue details %q", want, doc.MarkdownBody)
		}
	}
}

func TestJiraTimeDistinguishesNoEstimateFromZero(t *testing.T) {
	doc := godeplugin.DocumentView{}
	addJiraTimeDetails(&doc, JiraIssue{Key: "QA-42"})
	if !strings.Contains(doc.MarkdownBody, "未设置") || strings.Contains(doc.MarkdownBody, "0m") {
		t.Errorf("missing time fields rendered as zero in %q", doc.MarkdownBody)
	}
}

const (
	testTimeURI  = "gode-plugin://gode.atlassian/time/QA-42"
	testOtherLog = `{"id":"21","author":{"accountId":"other","displayName":"Ada"},"started":"2026-09-03T10:00:00.000-0700","timeSpentSeconds":1800}`
	testOwnLog   = `{"id":"22","author":{"accountId":"current","displayName":"Lin"},"started":"2026-09-04T12:00:00.000+0800","timeSpent":"1h","comment":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"Review fixes"}]}]}}`
)

func timeLogPages(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("startAt") {
	case "0":
		fmt.Fprintf(w, `{"startAt":0,"maxResults":1,"total":2,"worklogs":[%s]}`, testOtherLog)
	case "1":
		fmt.Fprintf(w, `{"startAt":1,"maxResults":1,"total":2,"worklogs":[%s]}`, testOwnLog)
	default:
		http.NotFound(w, r)
	}
}

func TestJiraTimeDocumentListsWorklogsAndExposesForms(t *testing.T) {
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rest/api/3/issue/QA-42", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, `{"key":"QA-42","fields":{"summary":"Review","timeoriginalestimate":10800,"timeestimate":5400,"timespent":5400}}`)
	})
	mux.HandleFunc("GET /rest/api/3/issue/QA-42/worklog", timeLogPages)
	cl := timeTestClient(t, mux.ServeHTTP)
	p := &AtlassianPlugin{client: cl}
	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: testTimeURI})
	if err != nil || doc.URI != testTimeURI {
		t.Fatalf("open time document = %+v, %v", doc, err)
	}
	md := doc.MarkdownBody
	otherStarted := time.Date(2026, 9, 3, 17, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04")
	ownStarted := time.Date(2026, 9, 4, 4, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04")
	for _, want := range []string{"3h", "1h 30m", "Lin", "Ada", "30m", otherStarted, ownStarted, "Review fixes", "/jira/QA-42", "/history/QA-42"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in %q", want, md)
		}
	}
	if strings.Index(md, "Lin") >= strings.Index(md, "Ada") {
		t.Errorf("expected latest log first in %q", md)
	}
	for _, id := range []string{"time_estimate", "time_edit", "refresh"} {
		if !slices.ContainsFunc(doc.Actions, func(a godeplugin.ActionButton) bool { return a.ID == id && a.Payload == "QA-42" }) {
			t.Errorf("missing action %s in %+v", id, doc.Actions)
		}
	}
	i := slices.IndexFunc(doc.Actions, func(a godeplugin.ActionButton) bool { return a.ID == "time_log" && a.Primary })
	if i < 0 {
		t.Fatal("missing primary worklog action")
	}
	r, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: "time_log", DocumentURI: doc.URI, Payload: doc.Actions[i].Payload})
	if err != nil || r.OpenPromptForm == nil || r.OpenPromptForm.Payload != "QA-42" || reads.Load() != 1 {
		t.Fatalf("open worklog from time document: %+v %v, reads=%d", r, err, reads.Load())
	}
	if !slices.ContainsFunc(r.OpenPromptForm.Fields, func(f godeplugin.PromptFormField) bool {
		return f.Key == "timeSpent" && f.Default == "1h 30m" && f.Type == "string" && f.Required
	}) {
		t.Fatalf("expected editable remaining time, got %+v", r.OpenPromptForm.Fields)
	}
}

func openTimeTestForm(t *testing.T, cl *CloudClient, id string) *godeplugin.PromptFormSpec {
	t.Helper()
	r, err := (&AtlassianPlugin{client: cl}).ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: id, Payload: "QA-42", DocumentURI: testTimeURI})
	if err != nil || r.OpenPromptForm == nil || r.OpenPromptForm.DocumentURI != testTimeURI || r.OpenPromptForm.Payload != "QA-42" {
		t.Fatalf("open %s form = %+v, %v", id, r, err)
	}
	return r.OpenPromptForm
}

func submitTimeTestForm(t *testing.T, cl *CloudClient, f *godeplugin.PromptFormSpec, values map[string]string) {
	t.Helper()
	for _, field := range f.Fields {
		if _, ok := values[field.Key]; !ok {
			values[field.Key] = field.Default
		}
	}
	res, err := (&AtlassianPlugin{client: cl}).ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{
		ActionID: f.SubmitActionID, Payload: f.Payload, DocumentURI: f.DocumentURI, FormValues: values,
	})
	if err != nil || !res.RefreshDocument || !res.RefreshView || res.ToastTone != "ok" {
		t.Fatalf("submit %s = %+v, %v", f.SubmitActionID, res, err)
	}
	for _, path := range []string{"jira/QA-42", "history/QA-42", "workload/"} {
		if !slices.Contains(res.InvalidateDocumentPrefixes, "gode-plugin://gode.atlassian/"+path) {
			t.Errorf("successful write did not invalidate %s", path)
		}
	}
}

func TestJiraTimeEstimateEditsOnlyOriginal(t *testing.T) {
	var writes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rest/api/3/issue/QA-42", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"key":"QA-42","fields":{"timeoriginalestimate":5400,"timeestimate":0,"timespent":5400}}`)
	})
	mux.HandleFunc("PUT /rest/api/3/issue/QA-42", func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		var got, want any
		err := json.NewDecoder(r.Body).Decode(&got)
		_ = json.Unmarshal([]byte(`{"update":{"timetracking":[{"edit":{"originalEstimate":"1d 2h 30m"}}]}}`), &want)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("unsafe or incorrect estimate edit: %+v %v", got, err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	cl := timeTestClient(t, mux.ServeHTTP)
	form := openTimeTestForm(t, cl, "time_estimate")
	if writes.Load() != 0 || len(form.Fields) != 1 || form.Fields[0].Key != "originalEstimate" || form.Fields[0].Default != "1h 30m" {
		t.Fatalf("expected a prefilled estimate without writing: %+v", form)
	}
	submitTimeTestForm(t, cl, form, map[string]string{"originalEstimate": " 1D 2h30m "})
	if writes.Load() != 1 {
		t.Errorf("got %d writes", writes.Load())
	}
}

func TestJiraTimeEstimateAcceptsExplicitZeroAndSurfacesPermissionErrors(t *testing.T) {
	var writes atomic.Int32
	cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/rest/api/3/issue/QA-42" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		writes.Add(1)
		http.Error(w, "no access", http.StatusForbidden)
	})
	r, err := (&AtlassianPlugin{client: cl}).ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{
		ActionID: "time_estimate_submit", Payload: "QA-42", DocumentURI: testTimeURI, FormValues: map[string]string{"originalEstimate": "0m"},
	})
	if writes.Load() != 1 || err == nil || !strings.Contains(err.Error(), "403") || r.RefreshDocument || len(r.InvalidateDocumentPrefixes) != 0 {
		t.Errorf("expected 403 with no invalidation after one edit attempt, got %+v %v (%d requests)", r, err, writes.Load())
	}
}

func TestJiraTimeLogFromKeyOnlyAction(t *testing.T) {
	// Already-open tabs from earlier versions only send the issue key.
	for _, tc := range []struct{ name, fields, want string }{
		{"remaining before original", `{"timetracking":{"originalEstimate":"2d","remainingEstimate":"1d 2h","timeSpent":"6h"}}`, "1d 2h"},
		{"localized duration", `{"timetracking":{"remainingEstimate":"4 小时","remainingEstimateSeconds":14400}}`, "4h"},
		{"original only", `{"timeoriginalestimate":14400}`, "4h"},
		{"zero remaining", `{"timeoriginalestimate":14400,"timeestimate":0}`, ""},
		{"zero text", `{"timetracking":{"originalEstimate":"4h","remainingEstimate":"0m"}}`, ""},
		{"spent without remaining", `{"timeoriginalestimate":14400,"timespent":3600}`, ""},
		{"not whole minutes", `{"timeestimate":75}`, ""},
		{"missing estimates", `{}`, ""},
		{"cannot fetch issue", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/rest/api/3/issue/QA-42" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				if tc.fields == "" {
					http.Error(w, "unavailable", http.StatusForbidden)
					return
				}
				fmt.Fprintf(w, `{"key":"QA-42","fields":%s}`, tc.fields)
			})
			form := openTimeTestForm(t, cl, "time_log")
			if !slices.ContainsFunc(form.Fields, func(f godeplugin.PromptFormField) bool {
				return f.Key == "timeSpent" && f.Default == tc.want && f.Required
			}) {
				t.Fatalf("want default %q, got %+v", tc.want, form.Fields)
			}
		})
	}
}

func TestJiraTimeLogSendsDurationLocalStartCommentAndAdjustment(t *testing.T) {
	var writes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rest/api/3/issue/QA-42", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"key":"QA-42","fields":{"timeestimate":5400}}`)
	})
	mux.HandleFunc("POST /rest/api/3/issue/QA-42/worklog", func(w http.ResponseWriter, r *http.Request) {
		n := writes.Add(1)
		var body map[string]json.RawMessage
		err := json.NewDecoder(r.Body).Decode(&body)
		start := time.Date(2026, 9, 4, 12, 30, 0, 0, time.Local).Format("2006-01-02T15:04:05.000-0700")
		if err != nil || string(body["timeSpent"]) != `"1h 30m"` || string(body["started"]) != fmt.Sprintf("%q", start) || len(body["timeSpentSeconds"]) != 0 {
			t.Errorf("invalid worklog %s, %v", body, err)
		}
		if r.URL.Query().Get("adjustEstimate") != "auto" {
			t.Errorf("expected automatic adjustment, got %s", r.URL.RawQuery)
		}
		if n == 1 {
			if ADFToMarkdown(body["comment"], nil) != "Review fixes" || !strings.Contains(string(body["comment"]), `"type":"doc"`) {
				t.Errorf("missing ADF comment %s", body)
			}
		} else if len(body["comment"]) != 0 {
			t.Errorf("empty comment must be omitted %s", body)
		}
		w.WriteHeader(http.StatusCreated)
	})
	cl := timeTestClient(t, mux.ServeHTTP)
	form := openTimeTestForm(t, cl, "time_log")
	// Confirm the prefilled duration without typing a replacement.
	submitTimeTestForm(t, cl, form, map[string]string{"started": "2026-09-04 12:30", "comment": "Review fixes"})
	// A form left open across a plugin upgrade must still use auto.
	submitTimeTestForm(t, cl, form, map[string]string{"timeSpent": "1h 30m", "started": "2026-09-04 12:30", "adjustEstimate": "保持不变", "comment": "  "})
	if writes.Load() != 2 {
		t.Errorf("got %d writes", writes.Load())
	}
}

func TestJiraTimeRejectsInvalidSubmissionsBeforeWriting(t *testing.T) {
	cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid submission triggered %s %s", r.Method, r.URL)
	})
	for _, tc := range []struct {
		id, key, duration, started string
	}{
		{"time_estimate_submit", "QA-42", "", ""},
		{"time_estimate_submit", "QA-42", "-30m", ""},
		{"time_estimate_submit", "QA-42", "3", ""},
		{"time_estimate_submit", "QA-42", "2m2m", ""},
		{"time_estimate_submit", "QA-43", "1h", ""},
		{"time_log_submit", "QA-42", "0m", "2026-09-04 12:30"},
		{"time_log_submit", "QA-42", "1h", "2026-02-30 12:30"},
		{"time_log_submit", "QA-42", "", "2026-09-04 12:30"},
		{"time_log_submit", "QA-42|4h", "1h", "2026-09-04 12:30"},
	} {
		res, err := NewAtlassianPlugin().executeTimeAction(t.Context(), cl, godeplugin.ActionExecuteParams{
			ActionID: tc.id, Payload: tc.key, DocumentURI: testTimeURI,
			FormValues: map[string]string{"originalEstimate": tc.duration, "timeSpent": tc.duration, "started": tc.started},
		})
		if err == nil || strings.Contains(err.Error(), "未知操作") || res.RefreshDocument {
			t.Errorf("invalid submit %+v returned %+v, %v", tc, res, err)
		}
	}
}

func TestJiraTimeEditVerifiesOwnWorklogAndOnlyUpdatesDuration(t *testing.T) {
	var writes atomic.Int32
	var changed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rest/api/3/myself", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"accountId":"current"}`) })
	mux.HandleFunc("GET /rest/api/3/issue/QA-42/worklog", timeLogPages)
	mux.HandleFunc("GET /rest/api/3/issue/QA-42/worklog/21", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, testOtherLog) })
	mux.HandleFunc("GET /rest/api/3/issue/QA-42/worklog/22", func(w http.ResponseWriter, r *http.Request) {
		if changed.Load() {
			fmt.Fprint(w, strings.Replace(testOwnLog, "1h", "2h", 1))
			return
		}
		fmt.Fprint(w, testOwnLog)
	})
	mux.HandleFunc("PUT /rest/api/3/issue/QA-42/worklog/{id}", func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		var body map[string]any
		err := json.NewDecoder(r.Body).Decode(&body)
		if r.PathValue("id") != "22" || r.URL.Query().Get("adjustEstimate") != "auto" || err != nil || len(body) != 1 || body["timeSpent"] != "45m" {
			t.Errorf("unexpected worklog edit %s %v %v", r.URL, body, err)
		}
		fmt.Fprint(w, `{"id":"22","timeSpentSeconds":2700}`)
	})
	cl := timeTestClient(t, mux.ServeHTTP)
	form := openTimeTestForm(t, cl, "time_edit")
	var option string
	for _, f := range form.Fields {
		if f.Key == "adjustEstimate" || (f.Key == "timeSpent" && f.Default != "") {
			t.Fatalf("unexpected adjustment picker or new-log default in edit form: %+v", f)
		}
		if f.Key == "worklog" && f.Type == "enum" && f.Required && f.Default == "" && len(f.Options) == 1 {
			option = f.Options[0]
		}
	}
	if !strings.Contains(option, "22") || !strings.Contains(option, "1h") || strings.Contains(option, "21 ·") {
		t.Fatalf("expected an explicit choice of only my log: %+v", form)
	}
	submitTimeTestForm(t, cl, form, map[string]string{"timeSpent": "45m", "worklog": option, "comment": "must not replace", "started": "2020-01-01 00:00"})
	if writes.Load() != 1 {
		t.Fatalf("expected one update, got %d", writes.Load())
	}
	changed.Store(true)
	for _, picked := range []string{option, strings.Replace(option, "22", "21", 1), "../22", ""} {
		res, err := NewAtlassianPlugin().executeTimeAction(t.Context(), cl, godeplugin.ActionExecuteParams{
			ActionID: form.SubmitActionID, Payload: form.Payload, DocumentURI: form.DocumentURI,
			FormValues: map[string]string{"timeSpent": "45m", "worklog": picked},
		})
		if err == nil || res.RefreshDocument || writes.Load() != 1 {
			t.Errorf("unsafe edit %q: %+v %v, writes=%d", picked, res, err, writes.Load())
		}
	}
}

func TestJiraTimeEditRejectsOtherAuthorsEvenWithMatchingOption(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rest/api/3/myself", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"accountId":"current"}`) })
	mux.HandleFunc("GET /rest/api/3/issue/QA-42/worklog", timeLogPages)
	mux.HandleFunc("GET /rest/api/3/issue/QA-42/worklog/22", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Replace(testOwnLog, "current", "other", 1))
	})
	cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unverified worklog edit %s %s", r.Method, r.URL)
		}
		mux.ServeHTTP(w, r)
	})
	form := openTimeTestForm(t, cl, "time_edit")
	for _, f := range form.Fields {
		if f.Key != "worklog" || len(f.Options) == 0 {
			continue
		}
		_, err := NewAtlassianPlugin().executeTimeAction(t.Context(), cl, godeplugin.ActionExecuteParams{
			ActionID: form.SubmitActionID, Payload: form.Payload, DocumentURI: form.DocumentURI,
			FormValues: map[string]string{"worklog": f.Options[0], "timeSpent": "45m"},
		})
		if err == nil {
			t.Fatal("edit accepted another author's worklog")
		}
		return
	}
	t.Fatal("no worklog picker")
}
