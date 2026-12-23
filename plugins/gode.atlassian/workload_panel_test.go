package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func findWidgetNode(n *godeplugin.Node, id string) *godeplugin.Node {
	if n == nil {
		return nil
	}
	if n.ID == id {
		return n
	}
	for i := range n.Children {
		if found := findWidgetNode(&n.Children[i], id); found != nil {
			return found
		}
	}
	return nil
}

var modernWidgetsHostCaps = []string{
	godeplugin.CapabilitySurface,
	godeplugin.CapabilityPanel,
	godeplugin.CapabilityProviders,
	godeplugin.CapabilityNative,
	godeplugin.CapabilityWidgets,
	godeplugin.CapabilityCanvas,
	godeplugin.CapabilityAction,
	godeplugin.CapabilityTabsClose,
}

func TestWorkloadPanelNativeViewAndActions(t *testing.T) {
	anchorDate := "2026-12-21" // Monday
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/api/3/search/jql":
			// Include:
			// 1. Overloaded Monday tasks (6h + 4h = 10h > 8h)
			// 2. Multi-day task across Tue-Wed (8h -> 4h/day)
			// 3. Task with valid dates but missing estimate (appears in BOTH Tasks and Pending!)
			// 4. Task missing dates (Pending only)
			_, _ = io.WriteString(w, `{
				"issues": [
					{"key":"YAAS-24676","fields":{"summary":"Harbor 前置提醒前后端联调","status":{"name":"待办","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-21","duedate":"2026-12-21","timeoriginalestimate":21600,"timespent":3600}},
					{"key":"YAAS-25083","fields":{"summary":"T0.2 SF 字段核对","status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"customfield_10015":"2026-12-21","duedate":"2026-12-21","timeoriginalestimate":14400,"timespent":0}},
					{"key":"YAAS-25086","fields":{"summary":"T1.3 数据逻辑整理","status":{"name":"待办","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-22","duedate":"2026-12-23","timeoriginalestimate":28800,"timespent":0}},
					{"key":"YAAS-25090","fields":{"summary":"未估时但已排期任务","status":{"name":"待办","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-24","duedate":"2026-12-24"}},
					{"key":"YAAS-25099","fields":{"summary":"待补全日期任务","status":{"name":"待办","statusCategory":{"key":"new"}}}}
				],
				"isLast": true
			}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: modernWidgetsHostCaps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	actRes, err := p.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{
		ActionID: "open_workload_panel",
		Payload:  "week|" + anchorDate,
	})
	if err != nil {
		t.Fatalf("ExecuteAction open_workload_panel: %v", err)
	}
	if actRes.OpenSurface == nil || actRes.OpenSurface.ProviderID != workloadPanelID {
		t.Fatalf("expected OpenSurface %q, got %+v", workloadPanelID, actRes.OpenSurface)
	}

	widgetsCap := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sess, st, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "wl-1",
		ProviderID:         workloadPanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &widgetsCap,
	}, nil)
	if err != nil || st.StateID != "panel" {
		t.Fatalf("Open workload_panel failed: st=%+v err=%v", st, err)
	}
	defer sess.Close(context.Background())

	validateView := func(label string) godeplugin.ViewResult {
		t.Helper()
		vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-1", ViewID: "main"})
		if err != nil {
			t.Fatalf("%s View: %v", label, err)
		}
		if err := godeplugin.ValidateViewWithCapabilities(vr, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
			t.Fatalf("%s ValidateViewWithCapabilities failed: %v", label, err)
		}
		return vr
	}

	// 1. Week view assertions
	vr := validateView("week")
	for _, mustExist := range []string{
		"wl_topbar", "wl_range_badge", "wl_period", "wl_kpi_row",
		"kpi_plan", "kpi_cap", "kpi_bal", "kpi_pend",
		"wl_days_card", "wl_days_row_0", "wl_day_card_0", "wl_day_over_0",
		"wl_tasks_card", "wl_log:YAAS-25083", "wl_log:YAAS-25090",
		"wl_pending_card", "wl_fix:YAAS-25090", "wl_fix:YAAS-25099",
	} {
		if findWidgetNode(vr.Root, mustExist) == nil {
			t.Fatalf("week view missing expected node %q", mustExist)
		}
	}

	// 2. Clicking "+ 记工时" emits plugin.action -> open_workspace with "|worklog"
	evRes, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "wl-1", ViewID: "main", NodeID: "wl_log:YAAS-25083", Type: "activate",
	})
	if err != nil {
		t.Fatalf("Event wl_log: %v", err)
	}
	if evRes.Effects == nil || len(*evRes.Effects) != 1 {
		t.Fatalf("expected 1 plugin.action effect, got %+v", evRes.Effects)
	}
	eff := (*evRes.Effects)[0]
	if eff.Type != "plugin.action" || eff.ActionID != "open_workspace" || eff.Payload != "YAAS-25083|worklog" {
		t.Fatalf("unexpected effect: %+v", eff)
	}

	// 3. Clicking "去工作台补全 →" emits plugin.action -> open_workspace with "|worklog"
	fixRes, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "wl-1", ViewID: "main", NodeID: "wl_fix:YAAS-25099", Type: "activate",
	})
	if err != nil {
		t.Fatalf("Event wl_fix: %v", err)
	}
	if fixRes.Effects == nil || len(*fixRes.Effects) != 1 || (*fixRes.Effects)[0].Payload != "YAAS-25099|worklog" {
		t.Fatalf("unexpected fix effect: %+v", fixRes.Effects)
	}

	// 4. Period switching: day, month, prev, next, today, refresh
	for _, period := range []string{"day", "month", "week"} {
		payload, _ := json.Marshal(map[string]string{"id": period})
		if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
			SessionID: "wl-1", ViewID: "main", NodeID: "wl_period", Type: "select", Payload: payload,
		}); err != nil {
			t.Fatalf("select period %s: %v", period, err)
		}
		validateView("period-" + period)
	}
	for _, btn := range []string{"wl_prev", "wl_next", "wl_today", "wl_refresh"} {
		if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
			SessionID: "wl-1", ViewID: "main", NodeID: btn, Type: "activate",
		}); err != nil {
			t.Fatalf("activate %s: %v", btn, err)
		}
		validateView("btn-" + btn)
	}

	// 5. EffectResult error reporting
	if er, ok := sess.(godeplugin.EffectReceiver); ok {
		if err := er.EffectResult(context.Background(), godeplugin.EffectResult{Status: "denied"}); err != nil {
			t.Fatalf("EffectResult: %v", err)
		}
		vrErr := validateView("effect-denied")
		if findWidgetNode(vrErr.Root, "err_banner") == nil {
			t.Fatal("expected err_banner after denied effect")
		}
	}
}

func TestWorkloadPanelCacheReuseAndBackwardsCompat(t *testing.T) {
	var searchCalls atomic.Int32
	today := time.Now().Format(time.DateOnly)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/rest/api/3/search/jql" {
			searchCalls.Add(1)
			_, _ = io.WriteString(w, `{"issues":[{"key":"YAAS-1","fields":{"summary":"Task 1","status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"customfield_10015":"`+today+`","duedate":"`+today+`","timeoriginalestimate":14400}}],"isLast":true}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	// 1. Legacy host (no ui.widgets/1, even with action/1): both atlassian.workload and open_workload_panel fall back to DocumentURI!
	legacy := NewAtlassianPlugin()
	_, err := legacy.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: []string{godeplugin.CapabilityAction},
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("legacy Initialize: %v", err)
	}
	legRes, err := legacy.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: "atlassian.workload"})
	if err != nil || !strings.HasPrefix(legRes.OpenDocumentURI, pluginRoot+"workload/week/") || legRes.OpenSurface != nil {
		t.Fatalf("legacy host expected OpenDocumentURI fallback, got %+v err=%v", legRes, err)
	}
	legPanelAct, err := legacy.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: "open_workload_panel", Payload: "day|" + today})
	if err != nil || legPanelAct.OpenDocumentURI != pluginRoot+"workload/day/"+today || legPanelAct.OpenSurface != nil {
		t.Fatalf("legacy host expected open_workload_panel fallback to DocumentURI, got %+v err=%v", legPanelAct, err)
	}
	if _, _, err := legacy.Open(context.Background(), godeplugin.OpenRequest{
		SessionID: "wl-nowidgets", ProviderID: workloadPanelID, Mode: "panel", Renderer: "native",
	}, nil); err == nil {
		t.Fatal("expected Open(workload_panel) without ui.widgets/1 to fail with CodeUnsupported")
	}

	// 2. Modern host (with ui.widgets/1): sidebar populates workload cache -> panel opens in 0 HTTP calls!
	p := NewAtlassianPlugin()
	_, err = p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: modernWidgetsHostCaps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	sbRes, err := p.QueryView(context.Background(), godeplugin.ViewQueryParams{Tab: "workload", FilterID: "week"})
	if err != nil || len(sbRes.Items) < 2 {
		t.Fatalf("QueryView workload: err=%v items=%d", err, len(sbRes.Items))
	}
	if sbRes.Items[0].ClickAction == nil || sbRes.Items[0].ClickAction.ID != "open_workload_panel" || sbRes.Items[0].Card == nil {
		t.Fatalf("expected header ViewCard ClickAction open_workload_panel, got %+v", sbRes.Items[0])
	}
	if !strings.HasPrefix(sbRes.Items[0].DocumentURI, pluginRoot+"workload/week/") {
		t.Fatalf("expected header fallback DocumentURI preserved, got %q", sbRes.Items[0].DocumentURI)
	}
	if sbRes.Items[1].Section == nil || sbRes.Items[1].Title != "今日排期任务" {
		t.Fatalf("expected today tasks section, got %+v", sbRes.Items[1])
	}
	if searchCalls.Load() != 1 {
		t.Fatalf("expected 1 sidebar search call, got %d", searchCalls.Load())
	}

	actRes, err := p.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: "atlassian.workload"})
	if err != nil || actRes.OpenSurface == nil || actRes.OpenSurface.ProviderID != workloadPanelID {
		t.Fatalf("modern host expected OpenSurface workload_panel, got %+v err=%v", actRes, err)
	}

	widgetsCap := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "wl-cache",
		ProviderID:         workloadPanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &widgetsCap,
	}, nil)
	if err != nil {
		t.Fatalf("Open workload_panel: %v", err)
	}
	defer sess.Close(context.Background())

	if searchCalls.Load() != 1 {
		t.Fatalf("expected 0 extra HTTP fetches on cached workload_panel Open, got %d total", searchCalls.Load())
	}

	// Invalidating any Jira issue clears workload cache so refresh re-queries.
	cl, _, _ := p.getClient()
	cl.jiraCache.invalidateIssue("YAAS-1")
	if _, ok := cl.jiraCache.getWorkload("week", today, time.Now()); ok {
		t.Fatal("expected workload cache cleared after invalidateIssue")
	}
}

func TestJiraWorkspacePrototypeAlignmentConfluenceRankingAndSubtasks(t *testing.T) {
	var createdParentKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			_, _ = io.WriteString(w, `{"accountId":"me-1","displayName":"Chuan Zhang"}`)
		case r.URL.Path == "/rest/api/3/project/YAAS":
			_, _ = io.WriteString(w, `{"issueTypes":[{"id":"10005","name":"子任务","subtask":true}]}`)
		case r.URL.Path == "/rest/api/3/issue" && r.Method == http.MethodPost:
			var body struct {
				Fields struct {
					Parent struct{ Key string } `json:"parent"`
				} `json:"fields"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdParentKey = body.Fields.Parent.Key
			_, _ = io.WriteString(w, `{"id":"9999","key":"YAAS-25088"}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25083":
			_, _ = io.WriteString(w, `{
				"key":"YAAS-25083",
				"fields":{
					"summary":"[后端] T0.2 SF 字段核对",
					"description":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"依据技术方案 §4 T0.2 核对字段"}]}]},
					"status":{"name":"待办","statusCategory":{"key":"new"}},
					"issuetype":{"name":"子任务","subtask":true},
					"priority":{"name":"P3"},
					"assignee":{"accountId":"me-1","displayName":"Chuan Zhang"},
					"parent":{"key":"YAAS-24526","fields":{"summary":"stream平台链接状态通知sf","issuetype":{"name":"Story"}}},
					"timeoriginalestimate":14400,
					"timeestimate":14400
				}
			}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25083/remotelink":
			// Only noisy weekly reports in Jira remotelinks (no design doc!).
			_, _ = io.WriteString(w, `[
				{"object":{"url":"https://team.atlassian.net/wiki/spaces/ENG/pages/1001/Weekly1","title":"Middle Platform - 2nd week of December 2026"}},
				{"object":{"url":"https://team.atlassian.net/wiki/spaces/ENG/pages/1002/Weekly2","title":"Middle Platform - 3rd week of December 2026"}},
				{"object":{"url":"https://team.atlassian.net/wiki/spaces/ENG/pages/1003/Queue","title":"研发排队三阶段清单"}}
			]`)
		case r.URL.Path == "/wiki/rest/api/search":
			// Smart findPlans CQL discovers the real tech spec!
			_, _ = io.WriteString(w, `{"results":[{"content":{"id":"8849201","title":"YAAS-24526 Stream 平台链接状态通知 Salesforce 技术方案","_links":{"webui":"/spaces/ENG/pages/8849201"}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25083/transitions":
			_, _ = io.WriteString(w, `{"transitions":[{"id":"21","name":"开始工作","to":{"name":"正在进行","statusCategory":{"key":"indeterminate"}}}]}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			var req struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.JQL, "parent = YAAS-24526") {
				_, _ = io.WriteString(w, `{"issues":[
					{"key":"YAAS-24883","fields":{"summary":"后端技术方案编写","issuetype":{"name":"子任务","subtask":true},"status":{"name":"已完成","statusCategory":{"key":"done"}},"assignee":{"accountId":"other-1","displayName":"Shuai Peng"}}},
					{"key":"YAAS-25083","fields":{"summary":"[后端] T0.2 SF 字段核对","issuetype":{"name":"子任务","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}},"assignee":{"accountId":"me-1","displayName":"Chuan Zhang"}}}
				],"isLast":true}`)
				return
			}
			_, _ = io.WriteString(w, `{"issues":[{"key":"YAAS-25083","fields":{"summary":"[后端] T0.2 SF 字段核对","issuetype":{"name":"子任务","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}},"assignee":{"accountId":"me-1","displayName":"Chuan Zhang"}}}],"isLast":true}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: modernWidgetsHostCaps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	p.setWorkspaceTarget(context.Background(), "YAAS-25083")

	widgetsCap := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "ws-proto",
		ProviderID:         jiraWorkspacePanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &widgetsCap,
	}, nil)
	if err != nil {
		t.Fatalf("Open workspace: %v", err)
	}
	defer sess.Close(context.Background())

	vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "ws-proto", ViewID: "main"})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vr, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateViewWithCapabilities overview: %v", err)
	}

	// 1. Parent return bar includes completion progress badge ("已完成 1/2")
	progBadge := findWidgetNode(vr.Root, "parent_progress_badge")
	if progBadge == nil || progBadge.Props.Text != "已完成 1/2" || progBadge.Props.Tone != "accent" {
		t.Fatalf("expected parent_progress_badge '已完成 1/2' (accent), got %+v", progBadge)
	}

	// 2. Detail tabs show "详情与子任务 (1/2)" and "工时 (余 4h)"
	tabNode := findWidgetNode(vr.Root, "detail_tab")
	if tabNode == nil || len(tabNode.Props.Items) != 3 {
		t.Fatalf("unexpected detail_tab: %+v", tabNode)
	}
	if tabNode.Props.Items[0].Title != "详情与子任务 (1/2)" {
		t.Fatalf("expected overview tab '详情与子任务 (1/2)', got %q", tabNode.Props.Items[0].Title)
	}
	if tabNode.Props.Items[2].Title != "工时 (余 4h)" {
		t.Fatalf("expected worklog tab '工时 (余 4h)', got %q", tabNode.Props.Items[2].Title)
	}

	// 3. Confluence linked docs: findPlans tech spec ranked #1 as "技术方案", collapsed to top 2 by default
	row0 := findWidgetNode(vr.Root, "linked_doc_row_0")
	if row0 == nil {
		t.Fatal("expected linked_doc_row_0")
	}
	tag0 := findWidgetNode(row0, "linked_doc_tag_0")
	title0 := findWidgetNode(row0, "linked_doc_title_0")
	open0 := findWidgetNode(row0, "open_doc:8849201")
	if tag0 == nil || !strings.HasPrefix(tag0.Props.Text, "技术方案") || title0 == nil || !strings.Contains(title0.Props.Text, "技术方案") || open0 == nil {
		t.Fatalf("expected findPlans tech spec ranked #1, got row0=%+v", row0)
	}
	if findWidgetNode(vr.Root, "linked_doc_row_2") != nil {
		t.Fatal("expected 3rd linked doc collapsed by default")
	}
	if findWidgetNode(vr.Root, "toggle_all_docs") == nil {
		t.Fatal("expected toggle_all_docs button when >2 linked docs exist")
	}

	// Expanding shows all 4 docs
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "ws-proto", ViewID: "main", NodeID: "toggle_all_docs", Type: "activate",
	}); err != nil {
		t.Fatalf("Event toggle_all_docs: %v", err)
	}
	vrExp, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "ws-proto", ViewID: "main"})
	if err != nil {
		t.Fatalf("View expanded: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vrExp, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateViewWithCapabilities expanded: %v", err)
	}
	if findWidgetNode(vrExp.Root, "linked_doc_row_3") == nil {
		t.Fatal("expected all 4 linked docs visible after toggle_all_docs")
	}

	// 4. Siblings card has filter tabs AND inline "+ 新建子任务" creating under parent YAAS-24526
	if findWidgetNode(vrExp.Root, "children_filter") == nil || findWidgetNode(vrExp.Root, "create_child_submit") == nil {
		t.Fatal("expected siblings_card to include children_filter and create_child_submit")
	}
	draftPayload, _ := json.Marshal(map[string]string{"value": "补充集成测试"})
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "ws-proto", ViewID: "main", NodeID: "new_child_summary", Type: "change", Payload: draftPayload,
	}); err != nil {
		t.Fatalf("Event new_child_summary: %v", err)
	}
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "ws-proto", ViewID: "main", NodeID: "create_child_submit", Type: "activate",
	}); err != nil {
		t.Fatalf("Event create_child_submit: %v", err)
	}
	if createdParentKey != "YAAS-24526" {
		t.Fatalf("expected subtask created under parent YAAS-24526, got %q", createdParentKey)
	}

	// 5. Worklog tab uses badge for wl_preset_label (fixing right-alignment)
	wlTabPayload, _ := json.Marshal(map[string]string{"id": "worklog"})
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "ws-proto", ViewID: "main", NodeID: "detail_tab", Type: "select", Payload: wlTabPayload,
	}); err != nil {
		t.Fatalf("select worklog tab: %v", err)
	}
	vrWL, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "ws-proto", ViewID: "main"})
	if err != nil {
		t.Fatalf("View worklog tab: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vrWL, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateViewWithCapabilities worklog: %v", err)
	}
	presetLbl := findWidgetNode(vrWL.Root, "wl_preset_label")
	if presetLbl == nil || presetLbl.Type != "badge" {
		t.Fatalf("expected wl_preset_label to be badge, got %+v", presetLbl)
	}
}

func TestWorkloadPanelRaceConfigInvalidationAndRestDay(t *testing.T) {
	// Verify:
	// 1. Slow Week-2 fetch cannot overwrite cached Week-1 after navigating back.
	// 2. ConfigChanged invalidates open workloadPanelSession and reloads new site/config.
	// 3. Weekend day view (Capacity == 0) + whitespace-only task.Status pass strict validation.
	week2Started := make(chan struct{}, 1)
	releaseWeek2 := make(chan struct{})
	var siteVersion atomic.Int32
	siteVersion.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/rest/api/3/search/jql" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		var req struct{ JQL string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.JQL, "2026-12-28") {
			select {
			case week2Started <- struct{}{}:
			default:
			}
			select {
			case <-releaseWeek2:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"issues":[{"key":"YAAS-W2","fields":{"summary":"Week2 Task","status":{"name":"待办","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-28","duedate":"2026-12-28","timeoriginalestimate":14400}}],"isLast":true}`)
			return
		}
		if siteVersion.Load() == 2 {
			_, _ = io.WriteString(w, `{"issues":[{"key":"NEW-9","fields":{"summary":"Switched Site Task","status":{"name":"   ","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-21","duedate":"2026-12-21","timeoriginalestimate":7200}}],"isLast":true}`)
			return
		}
		_, _ = io.WriteString(w, `{"issues":[{"key":"YAAS-W1","fields":{"summary":"Week1 Task","status":{"name":"   ","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-21","duedate":"2026-12-21","timeoriginalestimate":14400}}],"isLast":true}`)
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	evSrv := godeplugin.NewServer(io.Discard, p)
	p.SetServer(evSrv)
	caps := append(append([]string{}, modernWidgetsHostCaps...), godeplugin.CapabilityEvents)
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: caps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// Pre-populate Week 1 (Monday 2026-12-21) in cache.
	cl, _, _ := p.getClient()
	w1, err := p.loadWorkload(context.Background(), cl, "week", "2026-12-21")
	if err != nil {
		t.Fatalf("loadWorkload w1: %v", err)
	}
	cl.jiraCache.putWorkload("week", "2026-12-23", w1, time.Now()) // Wednesday canonicalizes to Monday!
	if _, ok := cl.jiraCache.getWorkload("week", "2026-12-21", time.Now()); !ok {
		t.Fatal("expected canonical week cache key to match Mon and Wed")
	}

	p.setWorkloadTarget(context.Background(), "week", "2026-12-21")
	widgetsCap := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "wl-race",
		ProviderID:         workloadPanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &widgetsCap,
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(context.Background())

	// Whitespace-only task.Status must NOT emit invalid badge!
	vr1, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-race", ViewID: "main"})
	if err != nil {
		t.Fatalf("View1: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vr1, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateView1 (whitespace status): %v", err)
	}

	// Navigate to Week 2 (slow in-flight fetch), then quickly back to Week 1 (cache hit!).
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{SessionID: "wl-race", ViewID: "main", NodeID: "wl_next", Type: "activate"}); err != nil {
		t.Fatalf("wl_next: %v", err)
	}
	select {
	case <-week2Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Week 2 request")
	}
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{SessionID: "wl-race", ViewID: "main", NodeID: "wl_prev", Type: "activate"}); err != nil {
		t.Fatalf("wl_prev: %v", err)
	}
	close(releaseWeek2)
	time.Sleep(80 * time.Millisecond)

	vrBack, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-race", ViewID: "main"})
	if err != nil {
		t.Fatalf("View back: %v", err)
	}
	if findWidgetNode(vrBack.Root, "wl_log:YAAS-W1") == nil || findWidgetNode(vrBack.Root, "wl_log:YAAS-W2") != nil {
		t.Fatal("stale Week 2 fetch clobbered cached Week 1 data!")
	}

	// ConfigChanged resets open workload session and reloads new site data.
	siteVersion.Store(2)
	if err := p.ConfigChanged(context.Background(), godeplugin.ConfigChangedParams{
		Config:  map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com", "workloadHoursPerDay": "6"},
		Secrets: map[string]string{"apiToken": "tok"},
	}); err != nil {
		t.Fatalf("ConfigChanged: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		vrSwitched, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-race", ViewID: "main"})
		if err != nil {
			t.Fatalf("View switched: %v", err)
		}
		if findWidgetNode(vrSwitched.Root, "wl_log:NEW-9") != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected ConfigChanged to reload open workload_panel with NEW-9")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Weekend day view (2026-12-26 Saturday, Capacity == 0): must show "休息日" and validate cleanly!
	p.setWorkloadTarget(context.Background(), "day", "2026-12-26")
	deadline = time.Now().Add(2 * time.Second)
	for {
		vrRest, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-race", ViewID: "main"})
		if err != nil {
			t.Fatalf("View rest day: %v", err)
		}
		if err := godeplugin.ValidateViewWithCapabilities(vrRest, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
			t.Fatalf("ValidateView rest day: %v", err)
		}
		if capCard := findWidgetNode(vrRest.Root, "kpi_cap"); capCard != nil && capCard.Props.Card != nil && capCard.Props.Card.Subtitle == "休息日" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected weekend day view kpi_cap subtitle '休息日'")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestJiraWorkspaceSingleSubtaskAndGenericRemoteTitleUpgrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			_, _ = io.WriteString(w, `{"accountId":"me-1","displayName":"Chuan Zhang"}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-301":
			_, _ = io.WriteString(w, `{
				"key":"YAAS-301",
				"fields":{
					"summary":"唯一子任务",
					"status":{"name":"待办","statusCategory":{"key":"new"}},
					"issuetype":{"name":"子任务","subtask":true},
					"parent":{"key":"YAAS-300","fields":{"summary":"父需求","issuetype":{"name":"Story"}}}
				}
			}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-301/remotelink":
			// Same page ID 7777777 with generic title "Confluence Page"
			_, _ = io.WriteString(w, `[{"object":{"url":"https://team.atlassian.net/wiki/pages/viewpage.action?pageId=7777777","title":"Confluence Page"}}]`)
		case r.URL.Path == "/wiki/rest/api/search":
			// findPlans finds same page ID with real tech spec title & webui link
			_, _ = io.WriteString(w, `{"results":[{"content":{"id":"7777777","title":"YAAS-300 详细技术方案","_links":{"webui":"/spaces/ENG/pages/7777777"}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-301/transitions":
			_, _ = io.WriteString(w, `{"transitions":[]}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			_, _ = io.WriteString(w, `{"issues":[{"key":"YAAS-301","fields":{"summary":"唯一子任务","issuetype":{"name":"子任务","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}}}}],"isLast":true}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: modernWidgetsHostCaps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	p.setWorkspaceTarget(context.Background(), "YAAS-301")

	widgetsCap := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "ws-single",
		ProviderID:         jiraWorkspacePanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &widgetsCap,
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(context.Background())

	vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "ws-single", ViewID: "main"})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vr, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateView: %v", err)
	}
	// Single-subtask parent still renders siblings_card + inline create_child_submit!
	if findWidgetNode(vr.Root, "siblings_card") == nil || findWidgetNode(vr.Root, "create_child_submit") == nil {
		t.Fatal("expected siblings_card and create_child_submit for single-subtask parent")
	}
	// Generic remote link title "Confluence Page" must be upgraded to "YAAS-300 详细技术方案"!
	title0 := findWidgetNode(vr.Root, "linked_doc_title_0")
	if title0 == nil || title0.Props.Text != "YAAS-300 详细技术方案" {
		t.Fatalf("expected generic remote title upgraded to 'YAAS-300 详细技术方案', got %+v", title0)
	}
}

func TestWorkloadPanelGanttCanvasAndFullClickability(t *testing.T) {
	anchorDate := "2026-12-21" // Monday
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/rest/api/3/search/jql" {
			_, _ = io.WriteString(w, `{
				"issues": [
					{"key":"YAAS-24676","fields":{"summary":"Harbor 联调","status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"customfield_10015":"2026-12-21","duedate":"2026-12-22","timeoriginalestimate":28800,"timespent":3600}},
					{"key":"YAAS-25083","fields":{"summary":"SF 字段核对","status":{"name":"待办","statusCategory":{"key":"new"}},"customfield_10015":"2026-12-21","duedate":"2026-12-21","timeoriginalestimate":14400}},
					{"key":"YAAS-25099","fields":{"summary":"待补全日期","status":{"name":"待办","statusCategory":{"key":"new"}}}}
				],
				"isLast": true
			}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	caps := append(append([]string{}, modernWidgetsHostCaps...), godeplugin.CapabilityCanvas)
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: caps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	p.setWorkloadTarget(context.Background(), "week", anchorDate)

	renderCaps := godeplugin.CapabilityList{godeplugin.CapabilityWidgets, godeplugin.CapabilityCanvas}
	sess, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "wl-gantt",
		ProviderID:         workloadPanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &renderCaps,
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(context.Background())

	// 1. Default view mode is "gantt" with valid ui.canvas/1 node + clickable detail keys.
	vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-gantt", ViewID: "main"})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	valCaps := []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets, godeplugin.CapabilityCanvas}
	if err := godeplugin.ValidateViewWithCapabilities(vr, valCaps); err != nil {
		t.Fatalf("ValidateViewWithCapabilities gantt: %v", err)
	}
	canvasNode := findWidgetNode(vr.Root, ganttCanvasID)
	if canvasNode == nil || canvasNode.Props.Canvas == nil {
		t.Fatal("expected gantt canvas node in default gantt mode")
	}
	if findWidgetNode(vr.Root, "wl_open:YAAS-25083") == nil || findWidgetNode(vr.Root, "wl_open_pd:YAAS-25099") == nil {
		t.Fatal("expected clickable issue key buttons in detail and pending tables")
	}

	// 2. CanvasProvider returns valid Gantt scene with day & task HitRegions.
	cp, ok := sess.(godeplugin.CanvasProvider)
	if !ok {
		t.Fatal("expected workloadPanelSession to implement CanvasProvider")
	}
	cReq := godeplugin.CanvasRequest{
		SessionID:    "wl-gantt",
		ViewID:       "main",
		NodeID:       ganttCanvasID,
		ViewVersion:  vr.ViewVersion,
		SceneVersion: canvasNode.Props.Canvas.SceneVersion,
	}
	scene, err := cp.Canvas(context.Background(), cReq)
	if err != nil {
		t.Fatalf("Canvas: %v", err)
	}
	if err := godeplugin.ValidateCanvasScene(cReq, scene); err != nil {
		t.Fatalf("ValidateCanvasScene: %v", err)
	}
	hitIDs := make(map[string]bool, len(scene.HitRegions))
	for _, h := range scene.HitRegions {
		hitIDs[h.ID] = true
	}
	for _, want := range []string{"day:2026-12-21", "day:2026-12-22", "task:YAAS-24676", "task:YAAS-25083"} {
		if !hitIDs[want] {
			t.Fatalf("missing expected canvas hitRegion %q (got %v)", want, hitIDs)
		}
	}

	// 3. Clicking a Gantt task bar opens Jira Workspace (detail tab).
	clickTask, _ := json.Marshal(godeplugin.CanvasClickPayload{
		HitID: "task:YAAS-25083", SceneVersion: cReq.SceneVersion, X: 120, Y: 160, ViewX: 120, ViewY: 160, Zoom: 1, Button: "left",
	})
	evTask, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "wl-gantt", ViewID: "main", NodeID: ganttCanvasID, Type: "canvas.click", Payload: clickTask,
	})
	if err != nil {
		t.Fatalf("canvas.click task: %v", err)
	}
	if effs := evTask.RequestedEffects(); len(effs) != 1 || effs[0].ActionID != "open_workspace" || effs[0].Payload != "YAAS-25083" {
		t.Fatalf("unexpected task click effect: %+v", effs)
	}

	// 4. Clicking a Gantt day header drills down into that day!
	clickDay, _ := json.Marshal(godeplugin.CanvasClickPayload{
		HitID: "day:2026-12-22", SceneVersion: cReq.SceneVersion, X: 300, Y: 20, ViewX: 300, ViewY: 20, Zoom: 1, Button: "left",
	})
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "wl-gantt", ViewID: "main", NodeID: ganttCanvasID, Type: "canvas.click", Payload: clickDay,
	}); err != nil {
		t.Fatalf("canvas.click day: %v", err)
	}
	vrDay, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-gantt", ViewID: "main"})
	if err != nil {
		t.Fatalf("View after day drill: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vrDay, valCaps); err != nil {
		t.Fatalf("ValidateViewWithCapabilities day drill: %v", err)
	}
	if badge := findWidgetNode(vrDay.Root, "wl_range_badge"); badge == nil || badge.Props.Text != "今日排期 · 2026-12-22" {
		t.Fatalf("expected day drill to 2026-12-22, got %+v", badge)
	}

	// 5. Switch back to week + "cards" mode -> day drill buttons & daily task buttons clickable!
	weekPayload, _ := json.Marshal(map[string]string{"id": "week"})
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{SessionID: "wl-gantt", ViewID: "main", NodeID: "wl_period", Type: "select", Payload: weekPayload})
	cardsPayload, _ := json.Marshal(map[string]string{"id": "cards"})
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{SessionID: "wl-gantt", ViewID: "main", NodeID: "wl_view_mode", Type: "select", Payload: cardsPayload})

	vrCards, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "wl-gantt", ViewID: "main"})
	if err != nil {
		t.Fatalf("View cards: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vrCards, valCaps); err != nil {
		t.Fatalf("ValidateViewWithCapabilities cards: %v", err)
	}
	if findWidgetNode(vrCards.Root, "wl_day_drill:2026-12-21") == nil || findWidgetNode(vrCards.Root, "wl_day_open:0:YAAS-25083") == nil {
		t.Fatal("expected clickable day drill and daily task buttons in cards mode")
	}
	evDayOpen, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "wl-gantt", ViewID: "main", NodeID: "wl_day_open:0:YAAS-25083", Type: "activate",
	})
	if err != nil {
		t.Fatalf("wl_day_open: %v", err)
	}
	if effs := evDayOpen.RequestedEffects(); len(effs) != 1 || effs[0].ActionID != "open_workspace" || effs[0].Payload != "YAAS-25083" {
		t.Fatalf("unexpected wl_day_open effect: %+v", effs)
	}
}

func TestJiraSidebarPrototypeAndWorkspaceTopbar(t *testing.T) {
	today := time.Now().Format(time.DateOnly)
	tomorrow := time.Now().AddDate(0, 0, 1).Format(time.DateOnly)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			_, _ = io.WriteString(w, `{"accountId":"me-1","displayName":"Chuan Zhang"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			_, _ = io.WriteString(w, `{"issues":[
				{"key":"YAAS-10","fields":{"summary":"今天到期的任务","status":{"name":"待办","statusCategory":{"key":"new"}},"priority":{"name":"P3"},"duedate":"`+today+`","timeestimate":7200}},
				{"key":"YAAS-11","fields":{"summary":"明天到期的任务","status":{"name":"待办","statusCategory":{"key":"new"}},"priority":{"name":"P3"},"duedate":"`+tomorrow+`","timeestimate":14400}}
			],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-10":
			_, _ = io.WriteString(w, `{"key":"YAAS-10","fields":{"summary":"今天到期的任务","status":{"name":"待办","statusCategory":{"key":"new"}},"issuetype":{"name":"Task"}}}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-11":
			_, _ = io.WriteString(w, `{"key":"YAAS-11","fields":{"summary":"明天到期的任务","status":{"name":"待办","statusCategory":{"key":"new"}},"issuetype":{"name":"Task"}}}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	_, err := p.Initialize(context.Background(), godeplugin.InitParams{
		ProtocolVersion:  godeplugin.ProtocolVersion,
		HostCapabilities: modernWidgetsHostCaps,
		Config:           map[string]string{"authMode": AuthModeAPIToken, "siteURL": srv.URL, "email": "dev@example.com"},
		Secrets:          map[string]string{"apiToken": "tok"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// Seed L3 detail cache for YAAS-10 to test warm-cache indicator on left Jira sidebar!
	cl, _, _ := p.getClient()
	cl.jiraCache.putDetail(&wsIssueDetail{wsIssueSummary: wsIssueSummary{Key: "YAAS-10", Summary: "今天到期的任务"}}, time.Now())

	vrSB, err := p.QueryView(context.Background(), godeplugin.ViewQueryParams{Tab: "jira", FilterID: "my_open", Options: &godeplugin.ViewOptions{}})
	if err != nil || len(vrSB.Items) != 2 {
		t.Fatalf("QueryView jira: err=%v len=%d", err, len(vrSB.Items))
	}
	it0, it1 := vrSB.Items[0], vrSB.Items[1]
	if it0.Card == nil || it0.Card.Deadline != "今天截止" || it0.Card.DeadlineTone != "error" {
		t.Fatalf("expected 今天截止 red (error), got %+v", it0.Card)
	}
	if it0.Card.Key != "YAAS-10 ●" || strings.TrimPrefix(it0.Title, it0.Card.Key+" ") != "今天到期的任务" {
		t.Fatalf("expected L3 warm-cache indicator without duplicating key in title, got key=%q title=%q", it0.Card.Key, it0.Title)
	}
	if it1.Card == nil || it1.Card.Deadline != "明天截止" || it1.Card.DeadlineTone != "warn" {
		t.Fatalf("expected 明天截止 yellow (warn), got %+v", it1.Card)
	}

	// Open Jira Workspace on YAAS-10 then switch to YAAS-11 -> verify native closable tabs + L3 badge + compact ↗
	p.setWorkspaceTarget(context.Background(), "YAAS-10")
	wCap := godeplugin.CapabilityList{godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID: "ws-top", ProviderID: jiraWorkspacePanelID, Mode: "panel", Renderer: "native", RenderCapabilities: &wCap,
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(context.Background())

	p.setWorkspaceTarget(context.Background(), "YAAS-11")
	vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "ws-top", ViewID: "main"})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vr, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateView topbar: %v", err)
	}
	tabsNode := findWidgetNode(vr.Root, "open_tabs")
	if tabsNode == nil || tabsNode.Type != "tabs" || !tabsNode.Props.Closable || len(tabsNode.Props.Items) != 2 {
		t.Fatalf("expected native closable open_tabs with 2 items, got %+v", tabsNode)
	}
	for _, id := range []string{"open_tabs", "swr_badge", "refresh", "act_open_browser"} {
		if findWidgetNode(vr.Root, id) == nil {
			t.Fatalf("missing topbar node %q", id)
		}
	}
	if badge := findWidgetNode(vr.Root, "swr_badge"); badge.Props.Text != "⚡ L3 缓存命中 · 0ms" {
		t.Fatalf("unexpected swr_badge text: %q", badge.Props.Text)
	}
	if br := findWidgetNode(vr.Root, "act_open_browser"); br.Props.Text != "↗" {
		t.Fatalf("expected compact browser button '↗', got %q", br.Props.Text)
	}
	// Close YAAS-11 tab via native tabs.close -> falls back cleanly to YAAS-10 (Closable becomes false)!
	closePayload, _ := json.Marshal(map[string]string{"id": "YAAS-11"})
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "ws-top", ViewID: "main", NodeID: "open_tabs", Type: "tabs.close", Payload: closePayload,
	}); err != nil {
		t.Fatalf("tabs.close: %v", err)
	}
	vrAfter, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "ws-top", ViewID: "main"})
	if err != nil {
		t.Fatalf("View after close: %v", err)
	}
	if err := godeplugin.ValidateViewWithCapabilities(vrAfter, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateView after close: %v", err)
	}
	tabsAfter := findWidgetNode(vrAfter.Root, "open_tabs")
	if tabsAfter == nil || tabsAfter.Props.Closable || len(tabsAfter.Props.Items) != 1 || tabsAfter.Props.Items[0].ID != "YAAS-10" {
		t.Fatalf("expected YAAS-11 closed and single non-closable YAAS-10 retained, got %+v", tabsAfter)
	}
}

func TestAtlassianManifestPanelRenderersUnique(t *testing.T) {
	raw, err := os.ReadFile("gode-plugin.json")
	if err != nil {
		t.Fatalf("ReadFile gode-plugin.json: %v", err)
	}
	var mf godeplugin.Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("Unmarshal manifest: %v", err)
	}
	if len(mf.Contributes.Panels) < 2 {
		t.Fatalf("expected at least 2 panels, got %d", len(mf.Contributes.Panels))
	}
	seenPanels := make(map[string]bool)
	for _, panel := range mf.Contributes.Panels {
		if panel.ID == "" || seenPanels[panel.ID] {
			t.Fatalf("invalid or duplicate panel id %q", panel.ID)
		}
		seenPanels[panel.ID] = true
		seenKind := make(map[string]bool)
		for _, r := range panel.Renderers {
			if r.Kind == "" || seenKind[r.Kind] {
				t.Fatalf("panel %q has invalid or duplicate renderer kind %q", panel.ID, r.Kind)
			}
			seenKind[r.Kind] = true
		}
	}
}
