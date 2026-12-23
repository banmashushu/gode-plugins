package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestJiraCacheSWRFreshStaleAndInvalidation(t *testing.T) {
	var c jiraCache
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	items := []wsIssueSummary{{Key: "YAAS-1", Summary: "Task 1", Status: "待办"}}
	c.putListSummaries("my_open", "", items, base)

	if got, fresh := c.getList("my_open", "", base.Add(10*time.Second)); fresh != cacheFresh || len(got) != 1 || got[0].Key != "YAAS-1" {
		t.Fatalf("expected fresh L1 hit, got fresh=%v items=%+v", fresh, got)
	}
	if got, fresh := c.getList("my_open", "", base.Add(jiraListFreshTTL+5*time.Second)); fresh != cacheStale || len(got) != 1 {
		t.Fatalf("expected stale L1 hit, got fresh=%v items=%+v", fresh, got)
	}
	if _, fresh := c.getList("my_open", "", base.Add(jiraListStaleTTL+time.Second)); fresh != cacheMiss {
		t.Fatalf("expected L1 miss after stale TTL, got %v", fresh)
	}

	// L2 summary must be populated automatically from L1 list and respect TTL.
	if sum, ok := c.getSummary("yaas-1", base.Add(time.Minute)); !ok || sum.Summary != "Task 1" {
		t.Fatalf("expected L2 summary hit, got ok=%v sum=%+v", ok, sum)
	}
	if _, ok := c.getSummary("yaas-1", base.Add(jiraSummaryTTL+time.Second)); ok {
		t.Fatal("expected L2 summary to expire after jiraSummaryTTL")
	}

	det := &wsIssueDetail{
		wsIssueSummary: wsIssueSummary{Key: "YAAS-1", Summary: "Task 1", Status: "待办"},
		Description:    "full body",
		LinkedDocs:     []wsLinkedDoc{{PageID: "8849201", Title: "Tech Spec"}},
	}
	c.putDetail(det, base)

	gotDet, fresh := c.getDetail("YAAS-1", base.Add(5*time.Second))
	if fresh != cacheFresh || gotDet == nil || gotDet.Description != "full body" || len(gotDet.LinkedDocs) != 1 {
		t.Fatalf("expected fresh L3 detail hit, got fresh=%v det=%+v", fresh, gotDet)
	}
	// Mutating returned clone must not corrupt cache.
	gotDet.Description = "mutated"
	again, _ := c.getDetail("YAAS-1", base.Add(6*time.Second))
	if again.Description != "full body" {
		t.Fatalf("cache detail was mutated through returned clone: %q", again.Description)
	}

	if _, fresh := c.getDetail("YAAS-1", base.Add(jiraDetailFreshTTL+5*time.Second)); fresh != cacheStale {
		t.Fatalf("expected stale L3 hit, got %v", fresh)
	}

	// Targeted invalidation drops detail, summary & lists while keeping other keys intact.
	c.putDetail(&wsIssueDetail{wsIssueSummary: wsIssueSummary{Key: "YAAS-2", Summary: "Task 2"}}, base)
	c.invalidateIssue("YAAS-1")
	if _, fresh := c.getDetail("YAAS-1", base.Add(time.Second)); fresh != cacheMiss {
		t.Fatalf("expected YAAS-1 invalidated, got %v", fresh)
	}
	if _, ok := c.getSummary("YAAS-1", base.Add(time.Second)); ok {
		t.Fatal("expected YAAS-1 L2 summary invalidated")
	}
	if _, fresh := c.getDetail("YAAS-2", base.Add(time.Second)); fresh != cacheFresh {
		t.Fatalf("expected YAAS-2 preserved, got %v", fresh)
	}
	if _, fresh := c.getList("my_open", "", base.Add(time.Second)); fresh != cacheMiss {
		t.Fatalf("expected L1 list cleared on mutation invalidation, got %v", fresh)
	}
}

func TestThreeWayLinkageAndWorkspaceSWR(t *testing.T) {
	var issueFetches atomic.Int32
	var searchFetches atomic.Int32
	today := time.Now().Format(time.DateOnly)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			_, _ = w.Write([]byte(`{"accountId":"me-1","displayName":"Chuan Zhang"}`))
		case r.URL.Path == "/rest/api/3/search/jql":
			searchFetches.Add(1)
			_, _ = w.Write([]byte(`{
				"issues": [
					{"key":"YAAS-101","fields":{"summary":"SF 字段核对","status":{"name":"待办","statusCategory":{"key":"new"}},"issuetype":{"name":"Sub-task","subtask":true},"priority":{"name":"P3"},"assignee":{"accountId":"me-1","displayName":"Chuan Zhang"},"duedate":"` + today + `","timeestimate":14400,"timeoriginalestimate":14400,"customfield_10015":"` + today + `"}},
					{"key":"YAAS-102","fields":{"summary":"上传字段验证","status":{"name":"待办","statusCategory":{"key":"new"}},"issuetype":{"name":"Sub-task","subtask":true},"priority":{"name":"P3"},"assignee":{"accountId":"me-1","displayName":"Chuan Zhang"},"duedate":"` + today + `","timeestimate":7200,"timeoriginalestimate":7200,"customfield_10015":"` + today + `"}}
				],
				"isLast": true
			}`))
		case r.URL.Path == "/rest/api/3/issue/YAAS-101":
			issueFetches.Add(1)
			_, _ = w.Write([]byte(`{
				"key":"YAAS-101",
				"fields":{
					"summary":"SF 字段核对",
					"description":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"参考方案"}]}]},
					"status":{"name":"待办","statusCategory":{"key":"new"}},
					"issuetype":{"name":"Sub-task","subtask":true},
					"priority":{"name":"P3"},
					"assignee":{"accountId":"me-1","displayName":"Chuan Zhang"},
					"duedate":"` + today + `",
					"timeestimate":14400
				}
			}`))
		case r.URL.Path == "/rest/api/3/issue/YAAS-101/remotelink":
			_, _ = w.Write([]byte(`[{"object":{"url":"https://team.atlassian.net/wiki/spaces/ENG/pages/8849201/Tech+Spec","title":"Stream 技术方案"}}]`))
		case r.URL.Path == "/rest/api/3/issue/YAAS-101/transitions":
			_, _ = w.Write([]byte(`{"transitions":[{"id":"21","name":"开始工作","to":{"name":"正在进行","statusCategory":{"key":"indeterminate"}}}]}`))
		case r.URL.Path == "/wiki/api/v2/pages/8849201":
			_, _ = w.Write([]byte(`{"id":"8849201","title":"Stream 技术方案","body":{"storage":{"value":"<p>方案正文</p>"}}}`))
		case strings.HasSuffix(r.URL.Path, "/children"):
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: []string{godeplugin.CapabilityAction},
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !p.actionEnabled() {
		t.Fatal("expected action/1 capability negotiated")
	}

	// 1. Left Jira sidebar populates L1 cache AND emits ClickAction -> open_workspace (preserving DocumentURI).
	vr, err := p.QueryView(context.Background(), godeplugin.ViewQueryParams{Tab: "jira", FilterID: "my_open"})
	if err != nil || len(vr.Items) != 2 {
		t.Fatalf("QueryView jira: err=%v items=%d", err, len(vr.Items))
	}
	firstItem := vr.Items[0]
	if firstItem.ClickAction == nil || firstItem.ClickAction.ID != "open_workspace" || firstItem.ClickAction.Payload != "YAAS-101" {
		t.Fatalf("expected ClickAction -> open_workspace for YAAS-101, got %+v", firstItem.ClickAction)
	}
	if firstItem.DocumentURI != pluginRoot+"jira/YAAS-101" {
		t.Fatalf("expected fallback DocumentURI preserved, got %q", firstItem.DocumentURI)
	}
	if searchFetches.Load() != 1 {
		t.Fatalf("expected 1 sidebar search fetch, got %d", searchFetches.Load())
	}

	// 2. Clicking Workload item executes open_workspace with "|worklog" suffix -> switches workspace directly to worklog tab.
	wlView, err := p.QueryView(context.Background(), godeplugin.ViewQueryParams{Tab: "workload", FilterID: "week"})
	if err != nil {
		t.Fatalf("QueryView workload: %v", err)
	}
	foundWorkloadAction := false
	for _, it := range wlView.Items {
		if it.Section != nil {
			for _, sub := range it.Section.Items {
				if sub.ClickAction != nil && sub.ClickAction.ID == "open_workspace" && strings.HasSuffix(sub.ClickAction.Payload, "|worklog") {
					foundWorkloadAction = true
				}
			}
		}
		if it.ClickAction != nil && it.ClickAction.ID == "open_workspace" && strings.HasSuffix(it.ClickAction.Payload, "|worklog") {
			foundWorkloadAction = true
		}
	}
	if !foundWorkloadAction {
		t.Fatalf("expected workload sidebar items to carry open_workspace|<tab> ClickAction: %+v", wlView.Items)
	}

	// 3. Execute open_workspace with YAAS-101|worklog and open the workspace panel.
	actRes, err := p.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: "open_workspace", Payload: "YAAS-101|worklog"})
	if err != nil || actRes.OpenSurface == nil || actRes.OpenSurface.ProviderID != jiraWorkspacePanelID {
		t.Fatalf("open_workspace action failed: err=%v res=%+v", err, actRes)
	}

	// Reset search counter to prove Open reuses L1 list cache from sidebar (0 extra list fetches!).
	beforeOpenSearches := searchFetches.Load()
	caps := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sessIface, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "s1",
		ProviderID:         jiraWorkspacePanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &caps,
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sess := sessIface.(*jiraWorkspaceSession)
	defer sess.Close(context.Background())

	if searchFetches.Load() != beforeOpenSearches {
		t.Fatalf("expected workspace Open to reuse L1 sidebar list cache with 0 search fetches, got +%d", searchFetches.Load()-beforeOpenSearches)
	}
	if issueFetches.Load() != 1 {
		t.Fatalf("expected 1 issue detail fetch, got %d", issueFetches.Load())
	}

	// Default layout is wide single-column (no duplicate sidebar!) and detailTab == "worklog".
	view1, err := sess.View(context.Background(), godeplugin.ViewRequest{ViewID: "main"})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	if view1.Root.Type != "column" {
		t.Fatalf("expected default wide single-column layout (sidebarOpen=false), got %q", view1.Root.Type)
	}
	if sess.detailTab != "worklog" {
		t.Fatalf("expected detailTab=worklog from workload jump, got %q", sess.detailTab)
	}

	// 4. Re-selecting YAAS-101 via setWorkspaceTarget hits L3 cache with 0 extra network fetches!
	p.setWorkspaceTargetTab(context.Background(), "YAAS-101", "overview")
	if issueFetches.Load() != 1 {
		t.Fatalf("expected L3 cache hit with 0 extra fetches, got %d", issueFetches.Load())
	}

	// 5. Native buttons emit plugin.action Effects for AI, Workload, and Linked Confluence doc!
	view2, err := sess.View(context.Background(), godeplugin.ViewRequest{ViewID: "main"})
	if err != nil {
		t.Fatalf("View2: %v", err)
	}
	rawView, _ := json.Marshal(view2.Root)
	for _, want := range []string{`"id":"status_select"`, `"id":"act_run_task"`, `"id":"act_send_to_ai"`, `"id":"toggle_more_actions"`, `"id":"open_doc:8849201"`, `"id":"toggle_sidebar"`} {
		if !strings.Contains(string(rawView), want) {
			t.Fatalf("expected %s in workspace view: %s", want, string(rawView))
		}
	}
	// Expanding "more" reveals secondary actions like act_workload and act_copy_branch.
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		ViewID: "main", OpID: "op-more", NodeID: "toggle_more_actions", Type: "activate",
	}); err != nil {
		t.Fatalf("Event toggle_more_actions: %v", err)
	}
	viewMore, err := sess.View(context.Background(), godeplugin.ViewRequest{ViewID: "main"})
	if err != nil {
		t.Fatalf("ViewMore: %v", err)
	}
	rawMore, _ := json.Marshal(viewMore.Root)
	for _, want := range []string{`"id":"act_workload"`, `"id":"act_copy_branch"`} {
		if !strings.Contains(string(rawMore), want) {
			t.Fatalf("expected %s after expanding more actions: %s", want, string(rawMore))
		}
	}

	evRes, err := sess.Event(context.Background(), godeplugin.EventRequest{
		ViewID: "main", OpID: "op-doc", NodeID: "open_doc:8849201", Type: "activate",
	})
	if err != nil {
		t.Fatalf("Event open_doc: %v", err)
	}
	effs := evRes.RequestedEffects()
	if len(effs) != 1 || effs[0].Type != "plugin.action" || effs[0].ActionID != "open_confluence_doc" || effs[0].Payload != "8849201" {
		t.Fatalf("unexpected open_doc effect: %+v", effs)
	}

	// Toggle embedded sidebar open -> root switches to "split".
	_, err = sess.Event(context.Background(), godeplugin.EventRequest{
		ViewID: "main", OpID: "op-toggle", NodeID: "toggle_sidebar", Type: "activate",
	})
	if err != nil {
		t.Fatalf("Event toggle_sidebar: %v", err)
	}
	view3, err := sess.View(context.Background(), godeplugin.ViewRequest{ViewID: "main"})
	if err != nil {
		t.Fatalf("View3: %v", err)
	}
	if view3.Root.Type != "split" {
		t.Fatalf("expected split layout after toggle_sidebar, got %q", view3.Root.Type)
	}

	// 6. Opening Confluence doc 8849201 now shows backlink to YAAS-101 with ClickAction -> open_workspace!
	confDoc, err := p.OpenDocument(context.Background(), godeplugin.DocumentOpenParams{URI: pluginRoot + "confluence/8849201"})
	if err != nil {
		t.Fatalf("OpenDocument confluence: %v", err)
	}
	if confDoc.Details == nil || len(confDoc.Details.Related) == 0 {
		t.Fatalf("expected Confluence backlink to YAAS-101 recorded from workspace, got %+v", confDoc.Details)
	}
	rel := confDoc.Details.Related[0]
	if rel.ID != "YAAS-101" || rel.ClickAction == nil || rel.ClickAction.ID != "open_workspace" || rel.ClickAction.Payload != "YAAS-101" {
		t.Fatalf("unexpected Confluence backlink ClickAction: %+v", rel)
	}

	// 7. Unsafe URL schemes in open_browser must be blocked.
	badRes, err := p.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: "open_browser", Payload: "file:///etc/passwd"})
	if err != nil || badRes.OpenURL != "" {
		t.Fatalf("expected unsafe open_browser URL blocked, got err=%v res=%+v", err, badRes)
	}
	okRes, err := p.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: "open_browser", Payload: " https://team.atlassian.net/browse/YAAS-101 "})
	if err != nil || okRes.OpenURL != "https://team.atlassian.net/browse/YAAS-101" {
		t.Fatalf("expected trimmed https open_browser URL accepted, got err=%v res=%+v", err, okRes)
	}
}
