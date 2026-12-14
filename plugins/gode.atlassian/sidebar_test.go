package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func sidebarPlugin(t *testing.T, handler http.HandlerFunc, cfg map[string]string) *AtlassianPlugin {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	if cfg == nil {
		cfg = map[string]string{}
	}
	cfg["siteURL"] = srv.URL
	cfg["email"] = "me@example.org"
	p := NewAtlassianPlugin()
	p.applyConfig(cfg, map[string]string{"apiToken": "mock"})
	return p
}

func querySidebar(t *testing.T, p *AtlassianPlugin, raw string) godeplugin.ViewQueryResult {
	t.Helper()
	var req godeplugin.ViewQueryParams
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	res, err := p.QueryView(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSidebarJiraComposesSearchFiltersAndSort(t *testing.T) {
	type request struct {
		JQL, NextPageToken string
		Fields             []string
	}
	requests := make(chan request, 2)
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/search/jql" {
			t.Errorf("unnecessary request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		var got request
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		requests <- got
		io.WriteString(w, `{"issues":[{"key":"EX-4","fields":{"summary":"Sync","status":{"name":"Review","statusCategory":{"key":"indeterminate"}},"priority":{"name":"P1"},"timeestimate":7200,"duedate":"2025-01-01"}}],"isLast":false,"nextPageToken":"more"}`)
	}, nil)
	res := querySidebar(t, p, `{"tab":"jira","filterId":"sprint","query":"同步","options":{"facets":{"status":["Review","QA"],"priority":["P1"],"project":["EX"]},"sort":"end","direction":"asc"},"cursor":"page2"}`)
	got := <-requests
	for _, part := range []string{"assignee = currentUser()", "sprint in openSprints()", `summary ~ "同步"`, `status in ("Review", "QA")`, `priority in ("P1")`, `project in ("EX")`, "ORDER BY duedate ASC"} {
		if !strings.Contains(got.JQL, part) {
			t.Errorf("missing %s in %s", part, got.JQL)
		}
	}
	if got.NextPageToken != "page2" {
		t.Errorf("cursor missing: %+v", got)
	}
	body, _ := json.Marshal(res)
	for _, part := range []string{`"nextCursor":"more"`, `"controls":`, `"cacheSeconds":60`, "逾期", "2h", "P1", "Review", "今日任务", "我创建的", "剩余工时"} {
		if !strings.Contains(string(body), part) {
			t.Errorf("missing %s in response", part)
		}
	}
}

func TestSidebarDocumentDetailsKeepActionsAndRelatedPages(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/QA-8":
			if !strings.Contains(r.URL.Query().Get("fields"), "customfield_10123") {
				t.Error("missing configured start field")
			}
			io.WriteString(w, `{"key":"QA-8","fields":{"summary":"排班同步","issuetype":{"name":"Story"},"status":{"name":"进行中"},"reporter":{"displayName":"Alice"},"customfield_10123":"2026-12-10","duedate":"2026-12-16","timeoriginalestimate":7200,"timespent":1800,"timeestimate":5400}}`)
		case "/rest/api/3/issue/QA-8/remotelink":
			io.WriteString(w, `[{"object":{"title":"QA-8 技术方案","url":"https://test.atlassian.net/wiki/spaces/ENG/pages/82/Plan"}}]`)
		case "/wiki/api/v2/pages/82":
			io.WriteString(w, `{"id":"82","title":"QA-8 技术方案","body":{"storage":{"value":"<h1>同步</h1>"}}}`)
		default:
			io.WriteString(w, `{"results":[]}`)
		}
	}, map[string]string{"workloadStartField": "10123"})
	issue, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: pluginRoot + "jira/QA-8"})
	if err != nil {
		t.Fatal(err)
	}
	if issue.Details == nil || issue.Details.Progress != .25 || issue.Details.Remaining != "1h 30m" {
		t.Errorf("time breakdown missing %+v", issue.Details)
	}
	data, _ := json.Marshal(issue)
	for _, v := range []string{"Alice", "2026-12-10", "2026-12-16", "查看排期", "一键执行任务", "改动历史", "管理工时", "QA-8 技术方案"} {
		if !strings.Contains(string(data), v) {
			t.Errorf("issue details missing %s", v)
		}
	}
	page, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: pluginRoot + "confluence/82"})
	if err != nil || page.Details == nil || len(page.Details.Related) != 1 || page.Details.Related[0].DocumentURI != issue.URI {
		t.Fatalf("backlink missing: %v %+v", err, page.Details)
	}
}

func TestPersonalSidebarIsScopedAndDoesNotTrackAIReads(t *testing.T) {
	cfg := map[string]string{}
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wiki/api/v2/pages/82":
			io.WriteString(w, `{"id":"82","title":"同步技术方案","body":{"storage":{"value":"private body"}}}`)
		case "/wiki/api/v2/pages/91":
			io.WriteString(w, `{"id":"91","title":"仅在 AI 中打开"}`)
		default:
			io.WriteString(w, `{"results":[]}`)
		}
	}, cfg)
	cl, _, _ := p.getClient()
	if _, err := p.openConfluenceDocument(t.Context(), cl, "91"); err != nil {
		t.Fatal(err)
	}
	d, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: pluginRoot + "confluence/82"})
	if err != nil {
		t.Fatal(err)
	}
	home := func() string {
		res := querySidebar(t, p, `{"tab":"confluence","options":{}}`)
		b, _ := json.Marshal(res)
		return string(b)
	}
	if data := home(); !strings.Contains(data, "同步技术方案") || strings.Contains(data, "仅在 AI") || strings.Contains(data, "private body") {
		t.Error("reading history must only contain UI page labels")
	}
	if d.Details == nil || d.Details.QuickAction == nil {
		t.Fatal("document has no favorite control")
	}
	a := d.Details.QuickAction
	result, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: a.ID, Payload: a.Payload, DocumentURI: d.URI})
	if err != nil || result.QuickAction == nil || !result.QuickAction.Primary {
		t.Fatalf("favorite not toggled: %+v %v", result, err)
	}
	if !strings.Contains(home(), "取消收藏") {
		t.Error("missing favorite")
	}
	cfg["email"] = "other@example.org"
	p.applyConfig(cfg, map[string]string{"apiToken": "mock"})
	if strings.Contains(home(), "同步技术方案") {
		t.Fatal("history leaked across accounts")
	}
}

func TestSidebarWikiScopedSearchWithCursorAndMetadata(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		cql := r.URL.Query().Get("cql")
		for _, part := range []string{`type = "page"`, `space in ("ENG", "OPS")`, `creator in ("abc")`, `lastmodified >= startOfDay("-7d")`, `text ~ "同步"`} {
			if !strings.Contains(cql, part) {
				t.Errorf("missing %q from %q", part, cql)
			}
		}
		if r.URL.Query().Get("cursor") != "p2" {
			t.Errorf("cursor lost: %s", r.URL)
		}
		io.WriteString(w, `{"results":[{"content":{"id":"12","title":"普通文档"}},{"content":{"id":"23","title":"同步方案","space":{"key":"ENG","name":"后端研发"},"history":{"createdBy":{"accountId":"abc","displayName":"Alice"}}},"lastModified":"2026-10-03T12:30:00.000Z","breadcrumbs":[{"label":"架构"}]}],"_links":{"next":"/rest/api/search?cursor=n%2B1"}}`)
	}, map[string]string{"confluenceSpaceKey": "ENG, OPS"})
	res := querySidebar(t, p, `{"tab":"confluence","query":"同步","options":{"facets":{"creator":["abc"],"age":["7"]}},"cursor":"p2"}`)
	if res.NextCursor != "n+1" || len(res.Items) != 2 || res.Items[0].DocumentURI != pluginRoot+"confluence/23" {
		t.Fatalf("missing rank/cursor %+v", res)
	}
	for _, v := range []string{"Alice", "2026-10-03", "后端研发", "架构"} {
		if !strings.Contains(res.Items[0].Subtitle, v) {
			t.Errorf("%s missing from %s", v, res.Items[0].Subtitle)
		}
	}
}

func TestSidebarSpacePinAndLazyChildren(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wiki/api/v2/spaces":
			io.WriteString(w, `{"results":[{"key":"DEV","id":"4","name":"工程"}],"_links":{"next":"/wiki/api/v2/spaces?cursor=b"}}`)
		case "/wiki/api/v2/spaces/4/pages":
			if r.URL.Query().Get("depth") != "root" {
				t.Error("missing root restriction")
			}
			io.WriteString(w, `{"results":[{"id":"8","title":"发布流程"}],"_links":{"next":"?cursor=kids"}}`)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}, nil)
	res := querySidebar(t, p, `{"tab":"confluence","filterId":"spaces","options":{}}`)
	if res.NextCursor != "b" || len(res.Items) == 0 {
		t.Fatalf("no space pagination: %+v", res)
	}
	var space godeplugin.ViewItem
	for _, it := range res.Items {
		if it.ID == "space:4" {
			space = it
		}
	}
	if space.QuickAction == nil {
		t.Fatal("no pin command")
	}
	_, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: space.QuickAction.ID, Payload: space.QuickAction.Payload})
	if err != nil {
		t.Fatal(err)
	}
	home := querySidebar(t, p, `{"tab":"confluence","options":{}}`)
	body, _ := json.Marshal(home)
	if !strings.Contains(string(body), "工程") {
		t.Error("pinned space missing")
	}
	page := querySidebar(t, p, `{"tab":"confluence","options":{},"parentId":"space:4"}`)
	if page.NextCursor != "kids" || len(page.Items) != 1 || page.Items[0].Title != "发布流程" || page.Items[0].QuickAction == nil {
		t.Fatalf("incorrect child page %+v", page)
	}
}

func TestSidebarSaveRestoreDeleteAndIsolatePreset(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"issues":[]}`) }, nil)
	save := godeplugin.ActionExecuteParams{ActionID: "sidebar.save", Payload: `{"name":"待测 P1","filterId":"sprint","query":"结算","options":{"sort":"end","direction":"asc","facets":{"priority":["P1"]}}}`}
	if r, err := p.ExecuteAction(t.Context(), save); err != nil || len(r.RefreshTabs) == 0 {
		t.Fatalf("cannot save %v %+v", err, r)
	}
	query := func() []godeplugin.ViewPreset {
		return querySidebar(t, p, `{"tab":"jira","options":{}}`).Controls.Saved
	}
	got := query()
	if len(got) != 1 || got[0].Query != "结算" || got[0].Options.Sort != "end" || got[0].Options.Facets["priority"][0] != "P1" {
		t.Fatalf("saved view %+v", got)
	}
	if _, err := p.ExecuteAction(t.Context(), save); err == nil {
		t.Error("silently overwrote named view")
	}
	if _, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: "sidebar.delete", Payload: "待测 P1"}); err != nil || len(query()) != 0 {
		t.Fatalf("cannot delete %v", err)
	}
}

func TestSidebarConfluencePersonalHomeDoesNotEnumerateSpaces(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected remote request on home %s", r.URL.Path)
		http.NotFound(w, r)
	}, nil)
	res := querySidebar(t, p, `{"tab":"confluence","options":{}}`)
	if res.ActiveFilt != "home" {
		t.Errorf("default to personal home, got %s", res.ActiveFilt)
	}
	data, _ := json.Marshal(res)
	for _, label := range []string{"我的收藏", "最近阅读", "我的工单关联", "常用空间", "我创建的"} {
		if !strings.Contains(string(data), label) {
			t.Errorf("missing %s", label)
		}
	}
}
