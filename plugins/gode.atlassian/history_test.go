package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestJiraHistoryShowsNewestFirstAcrossPagesAndFormatsTimeChanges(t *testing.T) {
	cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/rest/api/3/issue/QA-42/changelog" || r.URL.Query().Get("maxResults") == "" {
			t.Errorf("unexpected history request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("startAt") {
		case "0":
			fmt.Fprint(w, `{"startAt":0,"maxResults":1,"total":2,"isLast":false,"nextPage":"https://example.invalid","values":[
			  {"id":"1","author":{"displayName":"Lin"},"created":"2026-09-03T10:15:01.000+0800","items":[
			    {"field":"Time Original Estimate","fieldId":"timeoriginalestimate","from":null,"to":"7200"},
			    {"field":"status","from":"1","fromString":"Open","to":"2","toString":"In progress"}]}]}`)
		case "1":
			fmt.Fprint(w, `{"startAt":1,"total":2,"isLast":true,"values":[
			  {"id":"2","author":{"displayName":"Ada"},"created":"2026-09-04T10:15:01.000+0800","items":[
			    {"field":"timeestimate","fromString":"7200","toString":"5400"},
			    {"field":"timespent","from":0,"to":1800},
			    {"field":"Custom","fromString":"[x](file:///tmp/somewhere)","toString":"fixed"}]}]}`)
		default:
			t.Errorf("wrong startAt %q", r.URL.Query().Get("startAt"))
			http.NotFound(w, r)
		}
	})
	doc, err := (&AtlassianPlugin{client: cl}).OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: "gode-plugin://gode.atlassian/history/QA-42"})
	if err != nil {
		t.Fatal(err)
	}
	md := doc.MarkdownBody
	if doc.URI != "gode-plugin://gode.atlassian/history/QA-42" || strings.Index(md, "Ada") >= strings.Index(md, "Lin") {
		t.Fatalf("history order or URI incorrect %+v", doc)
	}
	created := time.Date(2026, 9, 3, 2, 15, 1, 0, time.UTC).Local().Format("2006-01-02 15:04")
	for _, want := range []string{"Lin", "Ada", created, "原始预估", "2h", "剩余预估", "1h 30m", "已用工时", "0m", "30m", "Open", "In progress", "Custom", "fixed"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing change %q in %q", want, md)
		}
	}
	if strings.Contains(md, "[x](file:") {
		t.Errorf("raw issue content turned into an active link %q", md)
	}
}

func TestJiraHistoryEmptyAndNonAdvancingPages(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
		wantErr  bool
	}{
		{"empty", `{"startAt":0,"total":0,"isLast":true,"values":[]}`, false},
		{"repeated", `{"startAt":0,"total":2,"values":[{"id":"1","items":[]}]}`, true},
		{"incomplete", `{"startAt":0,"isLast":false,"values":[]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := timeTestClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.response) })
			doc, err := NewAtlassianPlugin().openTimeDocument(t.Context(), cl, "history", "QA-42")
			if (err != nil) != tc.wantErr || !tc.wantErr && !strings.Contains(doc.MarkdownBody, "暂无") {
				t.Errorf("open history = %q, %v", doc.MarkdownBody, err)
			}
		})
	}
}
