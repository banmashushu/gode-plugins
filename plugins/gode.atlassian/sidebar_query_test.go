package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestJiraFiltersUseIDsWithLocalizedLabels(t *testing.T) {
	reqs := make(chan string, 3)
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ JQL string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		reqs <- req.JQL
		io.WriteString(w, `{"issues":[{"key":"QA-1","fields":{"issuetype":{"id":"12001","name":"子任务","subtask":true},"status":{"id":"14","name":"正在进行"},"priority":{"id":"4","name":"次要"}}}],"isLast":true}`)
	}, nil)
	initial := querySidebar(t, p, `{"filterId":"my_open","options":{}}`)
	<-reqs
	want := map[string]godeplugin.ViewFilter{"issuetype": {ID: "12001", Label: "子任务"}, "status": {ID: "14", Label: "正在进行"}, "priority": {ID: "4", Label: "次要"}}
	for _, f := range initial.Controls.Fields {
		if opt, ok := want[f.ID]; ok {
			if len(f.Options) != 1 || f.Options[0] != opt {
				t.Errorf("%s options: %+v", f.ID, f.Options)
			}
			delete(want, f.ID)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing facets %v", want)
	}
	for _, facets := range []string{`{"status":["14"],"priority":["4"],"issuetype":["12001"]}`, `{"status":["正在进行"],"priority":["次要"],"issuetype":["子任务"]}`} {
		querySidebar(t, p, `{"filterId":"my_open","options":{"facets":`+facets+`}}`)
		jql := <-reqs
		for _, clause := range []string{"assignee = currentUser()", "statusCategory != Done", `status in ("14")`, `priority in ("4")`, `issuetype in ("12001")`} {
			if !strings.Contains(jql, clause) {
				t.Errorf("missing %s in %s", clause, jql)
			}
		}
	}
}

func TestLegacySubtaskFilterBeforeDiscovery(t *testing.T) {
	req := godeplugin.ViewQueryParams{FilterID: "my_open", Options: &godeplugin.ViewOptions{Facets: map[string][]string{"issuetype": {"子任务", "Bug"}, "status": {"Review"}}}}
	got, _, _, err := sidebarJQL(req, defaultJiraJQL, "cf[47]", time.Now())
	if err != nil || !strings.Contains(got, `(issuetype in subTaskIssueTypes() OR issuetype in ("Bug"))`) || !strings.Contains(got, `status in ("Review")`) {
		t.Fatalf("legacy filters: %s, %v", got, err)
	}
}

func TestJiraQueryDatesEscapingAndOrdering(t *testing.T) {
	now := time.Date(2027, 1, 3, 23, 58, 0, 0, time.FixedZone("SGT", 8*3600)) // Sunday
	for _, tc := range []struct {
		view, query, base, sort string
		facets                  map[string][]string
		want                    []string
		reject                  string
	}{
		{view: "week", want: []string{`cf[47] <= "2027-01-03"`, `duedate >= "2026-12-28"`}},
		{view: "today", want: []string{`cf[47] <= "2027-01-03"`, `duedate >= "2027-01-03"`}},
		{view: "created", query: "sign in today", want: []string{"creator = currentUser()", `summary ~ "sign in today"`}},
		{view: "sprint", query: "qa-12", facets: map[string][]string{"priority": {"P1"}}, want: []string{"key = QA-12", `priority in ("P1")`}, reject: "sprint in"},
		{view: "my_open", base: `summary ~ "order by title" OR project = QA order by created DESC`, facets: map[string][]string{"assignee": {"$empty", "$me", `a"b`}}, want: []string{`(summary ~ "order by title" OR project = QA) AND`, `assignee is EMPTY OR assignee = currentUser() OR assignee in ("a\"b")`, "ORDER BY created DESC"}},
		{view: "sprint", query: `project = OPS ORDER BY priority DESC`, sort: "start", want: []string{"project = OPS", "ORDER BY cf[47] ASC"}, reject: "priority DESC"},
		{view: "created", query: `JQL: status = "Ready for Release"`, want: []string{`(status = "Ready for Release")`}, reject: "JQL:"},
		{view: "all", facets: map[string][]string{"due": {"next", "2027-01-15..2027-01-19"}}, want: []string{`duedate >= "2027-01-04"`, `duedate <= "2027-01-10"`, `duedate <= "2027-01-19"`, ") OR ("}},
	} {
		jql, _, _, err := sidebarJQL(godeplugin.ViewQueryParams{Query: tc.query, FilterID: tc.view, Options: &godeplugin.ViewOptions{Sort: tc.sort, Facets: tc.facets}}, tc.base, "cf[47]", now)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range tc.want {
			if !strings.Contains(jql, v) {
				t.Errorf("missing %s in %s", v, jql)
			}
		}
		if tc.reject != "" && strings.Contains(jql, tc.reject) {
			t.Errorf("%s leaked into %s", tc.reject, jql)
		}
	}
	for _, o := range []godeplugin.ViewOptions{{Sort: "x desc"}, {Sort: "end", Direction: "ascending"}, {Facets: map[string][]string{"due": {"2027-02-10..2027-01-04"}}}} {
		if _, _, _, err := sidebarJQL(godeplugin.ViewQueryParams{Options: &o}, defaultJiraJQL, "cf[47]", now); err == nil {
			t.Errorf("accepted invalid options %+v", o)
		}
	}
}

func TestSidebarSortRanksAndCursorGuards(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"issues":[
 {"key":"QA-5","fields":{"duedate":"2022-01-01","status":{"statusCategory":{"key":"done"}}}},
 {"key":"QA-4","fields":{"status":{"statusCategory":{"key":"new"}}}},
 {"key":"QA-3","fields":{"status":{"statusCategory":{"key":"indeterminate"}}}},
 {"key":"QA-2","fields":{"duedate":"2022-01-01","status":{"statusCategory":{"key":"new"}}}}
 ],"nextPageToken":"repeat"}`)
	}, nil)
	r := querySidebar(t, p, `{"options":{}}`)
	if len(r.Items) != 4 || r.Items[0].ID != "jira:QA-2" || r.Items[1].ID != "jira:QA-3" || r.Items[3].ID != "jira:QA-5" {
		t.Fatalf("smart ranking %+v", r.Items)
	}
	r = querySidebar(t, p, `{"options":{"sort":"updated","direction":"desc"}}`)
	if r.Items[0].ID != "jira:QA-5" {
		t.Error("server order was overridden")
	}
	if _, err := p.QueryView(t.Context(), godeplugin.ViewQueryParams{Options: &godeplugin.ViewOptions{}, Cursor: "repeat"}); err == nil {
		t.Error("nonadvancing cursor accepted")
	}
}

func TestWikiProfileRoundTripThroughHostState(t *testing.T) {
	cfg := map[string]string{}
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", r.URL) }, cfg)
	var buf bytes.Buffer
	godeplugin.NewServer(&buf, p)
	cl, _, _ := p.getClient()
	doc := godeplugin.DocumentView{URI: pluginRoot + "confluence/34", Title: "技术方案", MarkdownBody: "body should never be saved"}
	p.recordReading(cl, &doc)
	r := bufio.NewReader(&buf)
	raw, err := godeplugin.ReadMessage(r)
	var msg godeplugin.RPCMessage
	if err == nil {
		err = json.Unmarshal(raw, &msg)
	}
	if err != nil || msg.Method != godeplugin.MethodHostPersistState {
		t.Fatalf("no preferences emitted %v", err)
	}
	if strings.Contains(string(msg.Params), "never be saved") || strings.Contains(string(msg.Params), "mock") {
		t.Error("sensitive content in preferences")
	}
	var payload godeplugin.HostPersistStateParams
	if err := json.Unmarshal(msg.Params, &payload); err != nil {
		t.Fatal(err)
	}
	for k, v := range payload.Config {
		cfg[k] = v
	}
	restarted := NewAtlassianPlugin()
	restarted.applyConfig(cfg, map[string]string{"apiToken": "different"})
	got := querySidebar(t, restarted, `{"tab":"confluence","options":{}}`)
	if !strings.Contains(fmt.Sprint(got.Items[1].Section.Items), "技术方案") {
		t.Error("missing history after restart")
	}
	cfg["siteURL"] = "https://example.invalid"
	restarted.applyConfig(cfg, map[string]string{"apiToken": "different"})
	other := querySidebar(t, restarted, `{"tab":"confluence","options":{}}`)
	if len(other.Items[1].Section.Items) != 0 {
		t.Error("another site can see history")
	}
}

func TestWikiPaginationHonorsLinkHeaderWithoutFollowingExternalURLs(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<https://other.invalid/wiki/api/v2/spaces?cursor=a%2Bb>; rel="next"`)
		io.WriteString(w, `{"results":[{"id":"123","name":"研发","key":"DEV"}]}`)
	}, nil)
	res := querySidebar(t, p, `{"tab":"confluence","filterId":"spaces","options":{}}`)
	if res.NextCursor != "a+b" {
		t.Fatalf("expected decoded cursor only, got %q", res.NextCursor)
	}
}
