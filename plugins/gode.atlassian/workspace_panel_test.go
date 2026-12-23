package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestJiraWorkspaceWebViewLifecycleAndMutations(t *testing.T) {
	var mu sync.Mutex
	subtaskDone := false
	createdSubtask := false
	commented := false
	loggedWork := false

	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isDone := subtaskDone
		hasNew := createdSubtask
		mu.Unlock()

		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)

		case r.URL.Path == "/rest/api/3/project/PROJ":
			io.WriteString(w, `{"issueTypes":[{"id":"10001","name":"Story","subtask":false},{"id":"10005","name":"子任务","subtask":true}]}`)

		case r.URL.Path == "/rest/api/3/issue" && r.Method == http.MethodPost:
			var body struct {
				Fields struct {
					Parent    struct{ Key string }       `json:"parent"`
					IssueType struct{ ID string }        `json:"issuetype"`
					Summary   string                     `json:"summary"`
					Assignee  struct{ AccountID string } `json:"assignee"`
				} `json:"fields"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Fields.Parent.Key != "PROJ-100" || body.Fields.IssueType.ID != "10005" || body.Fields.Assignee.AccountID != "acc-1" {
				t.Errorf("unexpected create payload: %+v", body.Fields)
			}
			mu.Lock()
			createdSubtask = true
			mu.Unlock()
			io.WriteString(w, `{"id":"999","key":"PROJ-103"}`)

		case r.URL.Path == "/rest/api/3/search/jql":
			var req struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.JQL, "parent = PROJ-100") {
				status102 := `{"name":"进行中","statusCategory":{"key":"indeterminate"}}`
				if isDone {
					status102 = `{"name":"已完成","statusCategory":{"key":"done"}}`
				}
				extra := ""
				if hasNew {
					extra = `,{"key":"PROJ-103","fields":{"summary":"新增单元测试","issuetype":{"name":"子任务","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}},"assignee":{"accountId":"acc-1","displayName":"张三"}}}`
				}
				io.WriteString(w, `{"issues":[
					{"key":"PROJ-101","fields":{"summary":"表结构设计","issuetype":{"name":"子任务","subtask":true},"status":{"name":"已完成","statusCategory":{"key":"done"}},"assignee":{"accountId":"acc-1","displayName":"张三"}}},
					{"key":"PROJ-102","fields":{"summary":"鉴权中间件","issuetype":{"name":"子任务","subtask":true},"status":`+status102+`,"assignee":{"accountId":"acc-1","displayName":"张三"},"timeestimate":7200}}`+extra+`
				],"isLast":true}`)
				return
			}
			io.WriteString(w, `{"issues":[
				{"key":"PROJ-100","fields":{"summary":"多租户权限隔离","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"priority":{"name":"High"},"subtasks":[{"key":"PROJ-101","fields":{"status":{"statusCategory":{"key":"done"}}}},{"key":"PROJ-102","fields":{"status":{"statusCategory":{"key":"indeterminate"}}}}]}}
			],"isLast":true}`)

		case r.URL.Path == "/rest/api/3/issue/PROJ-100":
			io.WriteString(w, `{
				"key":"PROJ-100",
				"fields":{
					"summary":"多租户权限隔离",
					"issuetype":{"name":"Story"},
					"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},
					"priority":{"name":"High"},
					"assignee":{"accountId":"acc-1","displayName":"张三"},
					"subtasks":[
						{"key":"PROJ-101","fields":{"summary":"表结构设计","status":{"name":"已完成","statusCategory":{"key":"done"}}}},
						{"key":"PROJ-102","fields":{"summary":"鉴权中间件","status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}
					]
				}
			}`)

		case r.URL.Path == "/rest/api/3/issue/PROJ-102":
			status := `{"name":"进行中","statusCategory":{"key":"indeterminate"}}`
			if isDone {
				status = `{"name":"已完成","statusCategory":{"key":"done"}}`
			}
			io.WriteString(w, `{
				"key":"PROJ-102",
				"fields":{
					"summary":"鉴权中间件",
					"issuetype":{"name":"子任务","subtask":true},
					"status":`+status+`,
					"parent":{"key":"PROJ-100","fields":{"summary":"多租户权限隔离","issuetype":{"name":"Story"}}},
					"assignee":{"accountId":"acc-1","displayName":"张三"}
				}
			}`)

		case strings.HasSuffix(r.URL.Path, "/transitions") && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[{"id":"31","name":"完成","to":{"name":"已完成","statusCategory":{"key":"done"}}}]}`)

		case r.URL.Path == "/rest/api/3/issue/PROJ-102/transitions" && r.Method == http.MethodPost:
			mu.Lock()
			subtaskDone = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.URL.Path == "/rest/api/3/issue/PROJ-100/comment" && r.Method == http.MethodPost:
			mu.Lock()
			commented = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)

		case r.URL.Path == "/rest/api/3/issue/PROJ-100/worklog" && r.Method == http.MethodPost:
			mu.Lock()
			loggedWork = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)

		default:
			http.NotFound(w, r)
		}
	}, nil)

	// 1. Action opens surface panel targeting PROJ-100.
	actRes, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: "open_workspace", Payload: "PROJ-100"})
	if err != nil || actRes.OpenSurface == nil || actRes.OpenSurface.ProviderID != jiraWorkspacePanelID {
		t.Fatalf("unexpected open_workspace action result: %+v %v", actRes, err)
	}

	// 2. Open WebView panel session.
	sess, st, err := p.Open(t.Context(), godeplugin.OpenRequest{
		SessionID:  "s1",
		ProviderID: jiraWorkspacePanelID,
		Mode:       "panel",
		Renderer:   "webview",
	}, nil)
	if err != nil || st.StateID == "" {
		t.Fatalf("Open panel failed: %+v %v", st, err)
	}
	defer sess.Close(t.Context())

	readVM := func() (godeplugin.ViewResult, wsViewModel) {
		t.Helper()
		vr, err := sess.View(t.Context(), godeplugin.ViewRequest{SessionID: "s1", ViewID: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if err := godeplugin.ValidateSurfaceView(vr, "webview"); err != nil {
			t.Fatalf("ValidateSurfaceView(webview) failed: %v", err)
		}
		var vm wsViewModel
		if err := json.Unmarshal(vr.Root.Props.Data, &vm); err != nil {
			t.Fatal(err)
		}
		return vr, vm
	}

	sendMsg := func(opID string, payload any) {
		t.Helper()
		vr, _ := readVM()
		raw, _ := json.Marshal(payload)
		ev := godeplugin.EventRequest{
			SessionID:   "s1",
			ViewID:      "main",
			OpID:        opID,
			ViewVersion: vr.ViewVersion,
			Type:        "message",
			NodeID:      vr.Root.ID,
			Payload:     raw,
		}
		if err := godeplugin.ValidateEvent(vr.Root, ev, false); err != nil {
			t.Fatalf("ValidateEvent failed: %v", err)
		}
		if _, err := sess.Event(t.Context(), ev); err != nil {
			t.Fatalf("Event %s failed: %v", opID, err)
		}
	}

	_, vm := readVM()
	if !vm.Configured || vm.ActiveKey != "PROJ-100" || vm.ActiveIssue == nil || len(vm.ActiveIssue.Children) != 2 {
		t.Fatalf("initial parent VM unexpected: %+v", vm)
	}
	if vm.ActiveIssue.SubtaskDone != 1 || vm.ActiveIssue.SubtaskTotal != 2 {
		t.Fatalf("subtask counts wrong: %d/%d", vm.ActiveIssue.SubtaskDone, vm.ActiveIssue.SubtaskTotal)
	}

	// 3. Switch to subtask PROJ-102 -> verifies parent ref, siblings, and sidebar auto-expand.
	sendMsg("op-sel", wsMessage{Op: "select_issue", Key: "PROJ-102"})
	_, vm = readVM()
	if vm.ActiveKey != "PROJ-102" || vm.ActiveIssue.Parent == nil || vm.ActiveIssue.Parent.Key != "PROJ-100" {
		t.Fatalf("subtask parent missing: %+v", vm.ActiveIssue)
	}
	if len(vm.ActiveIssue.Siblings) != 2 || !vm.Expanded["PROJ-100"] {
		t.Fatalf("siblings or auto-expand missing: sibs=%d expanded=%v", len(vm.ActiveIssue.Siblings), vm.Expanded)
	}

	// 4. Transition subtask PROJ-102 to Done.
	sendMsg("op-tr", wsMessage{Op: "transition", Key: "PROJ-102", TransitionID: "31"})
	_, vm = readVM()
	if !vm.ActiveIssue.Done {
		t.Fatalf("expected PROJ-102 done after transition: %+v", vm.ActiveIssue)
	}

	// 5. Switch back to parent PROJ-100 and create a new subtask + comment + worklog.
	sendMsg("op-parent", wsMessage{Op: "select_issue", Key: "PROJ-100"})
	sendMsg("op-create", wsMessage{Op: "create_child", Key: "PROJ-100", Summary: "新增单元测试", AssignMe: true})
	_, vm = readVM()
	if len(vm.ActiveIssue.Children) != 3 || vm.ActiveIssue.Children[2].Key != "PROJ-103" {
		t.Fatalf("created subtask not visible in parent: %+v", vm.ActiveIssue.Children)
	}

	sendMsg("op-comment", wsMessage{Op: "add_comment", Key: "PROJ-100", Comment: "进度良好"})
	sendMsg("op-time", wsMessage{Op: "log_time", Key: "PROJ-100", TimeSpent: "1h"})
	if !commented || !loggedWork {
		t.Fatalf("expected comment & worklog mutations: commented=%v loggedWork=%v", commented, loggedWork)
	}
}

func TestJiraWorkspaceNativeFallbackValidatesAndNavigates(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case "/rest/api/3/search/jql":
			var req struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.JQL, "parent = PROJ-100") {
				io.WriteString(w, `{"issues":[{"key":"PROJ-101","fields":{"summary":"子任务一","issuetype":{"name":"子任务","subtask":true},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}],"isLast":true}`)
				return
			}
			io.WriteString(w, `{"issues":[{"key":"PROJ-100","fields":{"summary":"父任务","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"subtasks":[{"key":"PROJ-101","fields":{"status":{"statusCategory":{"key":"indeterminate"}}}}]}}],"isLast":true}`)
		case "/rest/api/3/issue/PROJ-100":
			io.WriteString(w, `{"key":"PROJ-100","fields":{"summary":"父任务","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"subtasks":[{"key":"PROJ-101","fields":{"summary":"子任务一","status":{"name":"进行中"}}}]}}`)
		case "/rest/api/3/issue/PROJ-101":
			io.WriteString(w, `{"key":"PROJ-101","fields":{"summary":"子任务一","issuetype":{"name":"子任务","subtask":true},"status":{"name":"进行中"},"parent":{"key":"PROJ-100","fields":{"summary":"父任务"}}}}`)
		default:
			io.WriteString(w, `{"transitions":[]}`)
		}
	}, nil)

	sess, _, err := p.Open(t.Context(), godeplugin.OpenRequest{
		SessionID:  "n1",
		ProviderID: jiraWorkspacePanelID,
		Mode:       "panel",
		Renderer:   "native",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())

	vr, err := sess.View(t.Context(), godeplugin.ViewRequest{SessionID: "n1", ViewID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := godeplugin.ValidateSurfaceView(vr, "native"); err != nil {
		t.Fatalf("ValidateSurfaceView(native) failed: %v", err)
	}

	// Click first subtask button in native fallback.
	ev := godeplugin.EventRequest{
		SessionID:   "n1",
		ViewID:      "main",
		OpID:        "n-open-kid",
		ViewVersion: vr.ViewVersion,
		Type:        "activate",
		NodeID:      "kid:0:PROJ-101",
	}
	if err := godeplugin.ValidateEvent(vr.Root, ev, false); err != nil {
		t.Fatalf("native ValidateEvent failed: %v", err)
	}
	if _, err := sess.Event(t.Context(), ev); err != nil {
		t.Fatal(err)
	}
	vr2, err := sess.View(t.Context(), godeplugin.ViewRequest{SessionID: "n1", ViewID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := godeplugin.ValidateSurfaceView(vr2, "native"); err != nil {
		t.Fatalf("post-nav native view invalid: %v", err)
	}
	raw, _ := json.Marshal(vr2)
	if !strings.Contains(string(raw), "返回父任务：PROJ-100") {
		t.Fatalf("expected parent back button in native subtask view: %s", string(raw))
	}
}

func TestJiraWorkspaceNativeWidgetsLifecycleAndMutations(t *testing.T) {
	var mu sync.Mutex
	subtaskDone := false
	createdSubtask := false
	commented := false
	loggedWork := false

	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isDone := subtaskDone
		hasNew := createdSubtask
		mu.Unlock()

		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case r.URL.Path == "/rest/api/3/project/PROJ":
			io.WriteString(w, `{"issueTypes":[{"id":"10001","name":"Story","subtask":false},{"id":"10005","name":"子任务","subtask":true}]}`)
		case r.URL.Path == "/rest/api/3/issue" && r.Method == http.MethodPost:
			mu.Lock()
			createdSubtask = true
			mu.Unlock()
			io.WriteString(w, `{"id":"999","key":"PROJ-103"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			var req struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.JQL, "parent = PROJ-100") {
				status102 := `{"name":"进行中","statusCategory":{"key":"indeterminate"}}`
				if isDone {
					status102 = `{"name":"已完成","statusCategory":{"key":"done"}}`
				}
				extra := ""
				if hasNew {
					extra = `,{"key":"PROJ-103","fields":{"summary":"原生单测","issuetype":{"name":"子任务","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}}}}`
				}
				io.WriteString(w, `{"issues":[
					{"key":"PROJ-101","fields":{"summary":"表结构设计","issuetype":{"name":"子任务","subtask":true},"status":{"name":"已完成","statusCategory":{"key":"done"}}}},
					{"key":"PROJ-102","fields":{"summary":"鉴权中间件","issuetype":{"name":"子任务","subtask":true},"status":`+status102+`}}`+extra+`
				],"isLast":true}`)
				return
			}
			io.WriteString(w, `{"issues":[
				{"key":"PROJ-100","fields":{"summary":"多租户权限隔离","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"priority":{"name":"High"},"subtasks":[{"key":"PROJ-101","fields":{"status":{"statusCategory":{"key":"done"}}}},{"key":"PROJ-102","fields":{"status":{"statusCategory":{"key":"indeterminate"}}}}]}}
			],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100":
			io.WriteString(w, `{
				"key":"PROJ-100",
				"fields":{
					"summary":"多租户权限隔离",
					"issuetype":{"name":"Story"},
					"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},
					"priority":{"name":"High"},
					"assignee":{"accountId":"acc-1","displayName":"张三"},
					"subtasks":[
						{"key":"PROJ-101","fields":{"summary":"表结构设计","status":{"name":"已完成","statusCategory":{"key":"done"}}}},
						{"key":"PROJ-102","fields":{"summary":"鉴权中间件","status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}
					]
				}
			}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-102":
			status := `{"name":"进行中","statusCategory":{"key":"indeterminate"}}`
			if isDone {
				status = `{"name":"已完成","statusCategory":{"key":"done"}}`
			}
			io.WriteString(w, `{
				"key":"PROJ-102",
				"fields":{
					"summary":"鉴权中间件",
					"issuetype":{"name":"子任务","subtask":true},
					"status":`+status+`,
					"parent":{"key":"PROJ-100","fields":{"summary":"多租户权限隔离","issuetype":{"name":"Story"}}}
				}
			}`)
		case strings.HasSuffix(r.URL.Path, "/transitions") && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[{"id":"31","name":"完成","to":{"name":"已完成","statusCategory":{"key":"done"}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-102/transitions" && r.Method == http.MethodPost:
			mu.Lock()
			subtaskDone = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100/comment" && r.Method == http.MethodPost:
			mu.Lock()
			commented = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100/worklog" && r.Method == http.MethodPost:
			mu.Lock()
			loggedWork = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(t.Context(), godeplugin.OpenRequest{
		SessionID:          "nw1",
		ProviderID:         jiraWorkspacePanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &caps,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())

	readView := func() godeplugin.ViewResult {
		t.Helper()
		vr, err := sess.View(t.Context(), godeplugin.ViewRequest{SessionID: "nw1", ViewID: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if err := godeplugin.ValidateViewWithCapabilities(vr, caps); err != nil {
			t.Fatalf("ValidateViewWithCapabilities(widgets) failed: %v", err)
		}
		if vr.Root == nil || (vr.Root.Type != "column" && vr.Root.Type != "split") {
			t.Fatalf("expected column or split root for ui.widgets/1 view, got %+v", vr.Root)
		}
		return vr
	}

	dispatch := func(opID, nodeID, evType string, payload any) godeplugin.ViewResult {
		t.Helper()
		vr := readView()
		var raw json.RawMessage
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			raw = b
		}
		ev := godeplugin.EventRequest{
			SessionID:   "nw1",
			ViewID:      "main",
			OpID:        opID,
			ViewVersion: vr.ViewVersion,
			NodeID:      nodeID,
			Type:        evType,
			Payload:     raw,
		}
		if err := godeplugin.ValidateEvent(vr.Root, ev, false); err != nil {
			t.Fatalf("ValidateEvent(%s %s) failed: %v", nodeID, evType, err)
		}
		if _, err := sess.Event(t.Context(), ev); err != nil {
			t.Fatalf("Event(%s) failed: %v", opID, err)
		}
		return readView()
	}

	// 0. Default layout is single-column wide; toggle_sidebar opens split view with embedded tree.
	if vr0 := readView(); vr0.Root.Type != "column" {
		t.Fatalf("expected default single-column wide layout, got %s", vr0.Root.Type)
	}
	vrSplit := dispatch("op-sb", "toggle_sidebar", "activate", nil)
	if vrSplit.Root.Type != "split" {
		t.Fatalf("expected split layout after toggle_sidebar, got %s", vrSplit.Root.Type)
	}

	// 1. Expand parent node in left tree.
	vr := dispatch("op-exp", "issue_tree", "tree.toggle", map[string]string{"id": "tr_root:PROJ-100"})
	raw, _ := json.Marshal(vr)
	if !strings.Contains(string(raw), "tr_child:PROJ-100:PROJ-102") {
		t.Fatalf("expected expanded child node in issue_tree: %s", string(raw))
	}

	// 2. Navigate to subtask via inline child row and transition it to Done via status_select.
	dispatch("op-kid", "kid_open:PROJ-102", "activate", nil)
	dispatch("op-tr", "status_select", "change", map[string]string{"value": "tr:31"})
	mu.Lock()
	doneOK := subtaskDone
	mu.Unlock()
	if !doneOK {
		t.Fatal("expected PROJ-102 transition mutation")
	}

	// 3. Return to parent PROJ-100 and create a new subtask.
	dispatch("op-back", "open:PROJ-100", "activate", nil)
	dispatch("op-sum", "new_child_summary", "change", map[string]string{"value": "原生单测"})
	vr = dispatch("op-create", "create_child_submit", "activate", nil)
	raw, _ = json.Marshal(vr)
	if !strings.Contains(string(raw), "PROJ-103") {
		t.Fatalf("expected created subtask PROJ-103 in native widgets view: %s", string(raw))
	}

	// 4. Switch to comments tab and add a comment.
	dispatch("op-tab-cm", "detail_tab", "select", map[string]string{"id": "comments"})
	dispatch("op-cm-in", "comment_input", "change", map[string]string{"value": "原生评论测试"})
	dispatch("op-cm-go", "comment_submit", "activate", nil)

	// 5. Switch to worklog tab, pick 2h preset, and log time.
	dispatch("op-tab-wl", "detail_tab", "select", map[string]string{"id": "worklog"})
	dispatch("op-wl-2h", "wl_preset:2h", "activate", nil)
	dispatch("op-wl-go", "worklog_submit", "activate", nil)

	mu.Lock()
	cmOK, wlOK := commented, loggedWork
	mu.Unlock()
	if !cmOK || !wlOK {
		t.Fatalf("expected comment and worklog mutations: commented=%v loggedWork=%v", cmOK, wlOK)
	}
}

func TestJiraWorkspaceServerViewVersionLifecycle(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			io.WriteString(w, `{"issues":[{"key":"PROJ-100","fields":{"summary":"主任务","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100":
			io.WriteString(w, `{"key":"PROJ-100","fields":{"summary":"主任务","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}`)
		case strings.HasSuffix(r.URL.Path, "/transitions"):
			io.WriteString(w, `{"transitions":[]}`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := godeplugin.NewServer(outW, p)
	if err := srv.RegisterSurface(jiraWorkspacePanelID, p, godeplugin.SurfaceOptions{
		Panel:   true,
		Native:  true,
		WebView: true,
		Widgets: true,
	}); err != nil {
		t.Fatalf("RegisterSurface: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, inR)
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		_ = outR.Close()
		<-done
	})

	br := bufio.NewReader(outR)
	call := func(id int, method string, params any) godeplugin.RPCMessage {
		t.Helper()
		rawParams, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		rawID, _ := json.Marshal(id)
		if err := godeplugin.WriteMessage(inW, godeplugin.RPCMessage{
			JSONRPC: "2.0",
			ID:      rawID,
			Method:  method,
			Params:  rawParams,
		}); err != nil {
			t.Fatalf("WriteMessage(%s): %v", method, err)
		}
		for {
			raw, err := godeplugin.ReadMessage(br)
			if err != nil {
				t.Fatalf("ReadMessage(%s): %v", method, err)
			}
			var msg godeplugin.RPCMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("Unmarshal(%s): %v", method, err)
			}
			if len(msg.ID) == 0 {
				continue // skip server notifications
			}
			if msg.Error != nil {
				t.Fatalf("RPC %s returned error %d: %s", method, msg.Error.Code, msg.Error.Message)
			}
			return msg
		}
	}

	// 1. Initialize server with surface + panel + native + widgets capabilities.
	call(1, godeplugin.MethodInitialize, godeplugin.InitParams{
		ProtocolVersion: godeplugin.ProtocolVersion,
		HostCapabilities: []string{
			godeplugin.CapabilitySurface,
			godeplugin.CapabilityPanel,
			godeplugin.CapabilityNative,
			godeplugin.CapabilityProviders,
			godeplugin.CapabilityWidgets,
		},
		Config:  map[string]string{"authMode": "api_token", "siteURL": p.siteURL, "email": "dev@example.com"},
		Secrets: map[string]string{"apiToken": "tok"},
	})

	// 2. Open panel (loadInitial selects PROJ-100, which must NOT bump first ViewVersion above 1).
	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	call(2, godeplugin.MethodSurfaceOpen, godeplugin.OpenRequest{
		SessionID:          "jw-rpc-1",
		ProviderID:         jiraWorkspacePanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &caps,
	})

	// 3. First surface/view on "main" MUST succeed with ViewVersion == 1.
	viewMsg := call(3, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
		SessionID: "jw-rpc-1",
		ViewID:    "main",
	})
	var vr godeplugin.ViewResult
	if err := json.Unmarshal(viewMsg.Result, &vr); err != nil || vr.ViewVersion != 1 {
		t.Fatalf("expected ViewVersion=1 on first main view, got %+v err=%v", vr, err)
	}

	// 4. Event increments "main" to ViewVersion == 2 and subsequent View returns 2.
	evMsg := call(4, godeplugin.MethodSurfaceEvent, godeplugin.EventRequest{
		SessionID:   "jw-rpc-1",
		ViewID:      "main",
		OpID:        "op-refresh",
		ViewVersion: vr.ViewVersion,
		NodeID:      "refresh",
		Type:        "activate",
	})
	var er godeplugin.EventResult
	if err := json.Unmarshal(evMsg.Result, &er); err != nil || er.ViewVersion != 2 {
		t.Fatalf("expected EventResult ViewVersion=2, got %+v err=%v", er, err)
	}
	viewMsg2 := call(5, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
		SessionID: "jw-rpc-1",
		ViewID:    "main",
	})
	var vr2 godeplugin.ViewResult
	if err := json.Unmarshal(viewMsg2.Result, &vr2); err != nil || vr2.ViewVersion != 2 {
		t.Fatalf("expected ViewVersion=2 on refreshed main view, got %+v err=%v", vr2, err)
	}

	// 5. A second ViewID ("split") MUST still start at ViewVersion == 1.
	splitMsg := call(6, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
		SessionID: "jw-rpc-1",
		ViewID:    "split",
	})
	var vrSplit godeplugin.ViewResult
	if err := json.Unmarshal(splitMsg.Result, &vrSplit); err != nil || vrSplit.ViewVersion != 1 {
		t.Fatalf("expected ViewVersion=1 on new split view, got %+v err=%v", vrSplit, err)
	}

	// 6. Detaching "main" and re-opening it MUST start at ViewVersion == 1 again.
	call(7, godeplugin.MethodSurfaceDetach, godeplugin.DetachRequest{
		SessionID: "jw-rpc-1",
		ViewID:    "main",
	})
	reopenMsg := call(8, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
		SessionID: "jw-rpc-1",
		ViewID:    "main",
	})
	var vrReopen godeplugin.ViewResult
	if err := json.Unmarshal(reopenMsg.Result, &vrReopen); err != nil || vrReopen.ViewVersion != 1 {
		t.Fatalf("expected ViewVersion=1 after detach+reopen, got %+v err=%v", vrReopen, err)
	}
}

func TestJiraWorkspaceUXOptimizationsEndToEnd(t *testing.T) {
	var mu sync.Mutex
	issue100Hits := 0
	var gotResolutionID string

	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			var req struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.JQL, "parent = PROJ-100") {
				io.WriteString(w, `{"issues":[
					{"key":"PROJ-101","fields":{"summary":"已完成子任务","issuetype":{"name":"子任务","subtask":true},"status":{"name":"已完成","statusCategory":{"key":"done"}},"assignee":{"accountId":"acc-1","displayName":"张三"}}},
					{"key":"PROJ-102","fields":{"summary":"未完成我的子任务","issuetype":{"name":"子任务","subtask":true},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"assignee":{"accountId":"acc-1","displayName":"张三"}}},
					{"key":"PROJ-103","fields":{"summary":"未完成他人子任务","issuetype":{"name":"子任务","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}},"assignee":{"accountId":"acc-2","displayName":"李四"}}}
				],"isLast":true}`)
				return
			}
			io.WriteString(w, `{"issues":[
				{"key":"PROJ-100","fields":{"summary":"主任务","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"subtasks":[{"key":"PROJ-101"},{"key":"PROJ-102"},{"key":"PROJ-103"}]}}
			],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100":
			if r.URL.Query().Get("fields") == "resolution" {
				io.WriteString(w, `{"fields":{"resolution":null}}`)
				return
			}
			mu.Lock()
			issue100Hits++
			mu.Unlock()
			io.WriteString(w, `{
				"key":"PROJ-100",
				"fields":{
					"summary":"主任务",
					"issuetype":{"name":"Story"},
					"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},
					"subtasks":[{"key":"PROJ-101"},{"key":"PROJ-102"},{"key":"PROJ-103"}],
					"comment":{"comments":[
						{"id":"c1","author":{"displayName":"张三"},"created":"2026-12-20T10:00:00.000+0800","body":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"最早评论"}]}]}},
						{"id":"c2","author":{"displayName":"李四"},"created":"2026-12-21T10:00:00.000+0800","body":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"最新评论"}]}]}}
					]}
				}
			}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-102":
			io.WriteString(w, `{
				"key":"PROJ-102",
				"fields":{
					"summary":"未完成我的子任务",
					"issuetype":{"name":"子任务","subtask":true},
					"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},
					"parent":{"key":"PROJ-100","fields":{"summary":"主任务","issuetype":{"name":"Story"}}}
				}
			}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100/transitions" && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[{
				"id":"31",
				"name":"完成",
				"to":{"name":"已完成","statusCategory":{"key":"done"}},
				"fields":{
					"resolution":{
						"name":"解决方案",
						"required":true,
						"operations":["set"],
						"schema":{"type":"resolution"},
						"allowedValues":[{"id":"10000","name":"Done"}]
					}
				}
			}]}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-102/transitions" && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[]}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100/transitions" && r.Method == http.MethodPost:
			var body struct {
				Fields struct {
					Resolution struct {
						ID string `json:"id"`
					} `json:"resolution"`
				} `json:"fields"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotResolutionID = body.Fields.Resolution.ID
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := godeplugin.NewServer(outW, p)
	if err := srv.RegisterSurface(jiraWorkspacePanelID, p, godeplugin.SurfaceOptions{
		Panel: true, Native: true, WebView: true, Widgets: true,
	}); err != nil {
		t.Fatalf("RegisterSurface: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, inR) }()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		_ = outR.Close()
		<-done
	})

	br := bufio.NewReader(outR)
	call := func(id int, method string, params any) godeplugin.RPCMessage {
		t.Helper()
		rawParams, _ := json.Marshal(params)
		rawID, _ := json.Marshal(id)
		if err := godeplugin.WriteMessage(inW, godeplugin.RPCMessage{
			JSONRPC: "2.0", ID: rawID, Method: method, Params: rawParams,
		}); err != nil {
			t.Fatalf("WriteMessage(%s): %v", method, err)
		}
		for {
			raw, err := godeplugin.ReadMessage(br)
			if err != nil {
				t.Fatalf("ReadMessage(%s): %v", method, err)
			}
			var msg godeplugin.RPCMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("Unmarshal(%s): %v", method, err)
			}
			if len(msg.ID) == 0 {
				continue
			}
			if msg.Error != nil {
				t.Fatalf("RPC %s error %d: %s", method, msg.Error.Code, msg.Error.Message)
			}
			return msg
		}
	}

	call(1, godeplugin.MethodInitialize, godeplugin.InitParams{
		ProtocolVersion: godeplugin.ProtocolVersion,
		HostCapabilities: []string{
			godeplugin.CapabilitySurface,
			godeplugin.CapabilityPanel,
			godeplugin.CapabilityNative,
			godeplugin.CapabilityProviders,
			godeplugin.CapabilityWidgets,
		},
		Config:  map[string]string{"authMode": "api_token", "siteURL": p.siteURL, "email": "dev@example.com"},
		Secrets: map[string]string{"apiToken": "tok"},
	})

	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	call(2, godeplugin.MethodSurfaceOpen, godeplugin.OpenRequest{
		SessionID: "ux-1", ProviderID: jiraWorkspacePanelID, Mode: "panel", Renderer: "native", RenderCapabilities: &caps,
	})

	getView := func(id int) godeplugin.ViewResult {
		t.Helper()
		m := call(id, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{SessionID: "ux-1", ViewID: "main"})
		var vr godeplugin.ViewResult
		if err := json.Unmarshal(m.Result, &vr); err != nil {
			t.Fatal(err)
		}
		return vr
	}
	sendEv := func(id int, opID string, ver uint64, nodeID, typ, payload string) godeplugin.EventResult {
		t.Helper()
		var raw json.RawMessage
		if payload != "" {
			raw = json.RawMessage(payload)
		}
		m := call(id, godeplugin.MethodSurfaceEvent, godeplugin.EventRequest{
			SessionID: "ux-1", ViewID: "main", OpID: opID, ViewVersion: ver, NodeID: nodeID, Type: typ, Payload: raw,
		})
		var er godeplugin.EventResult
		if err := json.Unmarshal(m.Result, &er); err != nil {
			t.Fatal(err)
		}
		return er
	}

	// 1. Initial view has ViewVersion == 1 and required-field transition option in status_select.
	vr := getView(3)
	if vr.ViewVersion != 1 {
		t.Fatalf("want initial ViewVersion=1, got %d", vr.ViewVersion)
	}
	raw, _ := json.Marshal(vr)
	if !strings.Contains(string(raw), "toggle_sidebar") || !strings.Contains(string(raw), "→ 已完成 · 完成（需填项）") {
		t.Fatalf("expected sidebar toggle and required-field transition option: %s", string(raw))
	}
	// Expand embedded sidebar to test sidebar count badge, search_input, and issue_tree.
	er := sendEv(301, "op-open-sb", vr.ViewVersion, "toggle_sidebar", "activate", `{}`)
	if er.Refresh != "view" {
		t.Fatalf("expected Refresh=view on toggle_sidebar, got %+v", er)
	}
	vr = getView(302)
	raw, _ = json.Marshal(vr)
	if !strings.Contains(string(raw), "1 条") {
		t.Fatalf("expected sidebar count badge after expanding sidebar: %s", string(raw))
	}

	// 2. Typing into draft inputs returns Refresh: "none" and keeps ViewVersion unchanged.
	er = sendEv(4, "op-search-draft", vr.ViewVersion, "search_input", "change", `{"value":"foo"}`)
	if er.Refresh != "none" || er.ViewVersion != vr.ViewVersion {
		t.Fatalf("expected Refresh=none for search_input change, got %+v", er)
	}
	er = sendEv(5, "op-child-draft", vr.ViewVersion, "new_child_summary", "change", `{"value":"draft child"}`)
	if er.Refresh != "none" || er.ViewVersion != vr.ViewVersion {
		t.Fatalf("expected Refresh=none for new_child_summary change, got %+v", er)
	}

	// 3. Re-selecting already-active PROJ-100 returns Refresh: "none" with zero extra Jira fetches.
	mu.Lock()
	hitsBefore := issue100Hits
	mu.Unlock()
	er = sendEv(6, "op-same-issue", vr.ViewVersion, "issue_tree", "tree.select", `{"id":"tr_root:PROJ-100"}`)
	if er.Refresh != "none" {
		t.Fatalf("expected Refresh=none when clicking active issue, got %+v", er)
	}
	mu.Lock()
	hitsAfter := issue100Hits
	mu.Unlock()
	if hitsAfter != hitsBefore {
		t.Fatalf("expected zero extra Jira requests for same issue, hits %d -> %d", hitsBefore, hitsAfter)
	}

	// 4. Filter children to "open" (2 items) and "mine" (2 items: PROJ-101 & PROJ-102).
	er = sendEv(7, "op-flt-open", vr.ViewVersion, "children_filter", "select", `{"id":"open"}`)
	vr = getView(8)
	raw, _ = json.Marshal(vr)
	if strings.Contains(string(raw), `"id":"kid_row:PROJ-101"`) || !strings.Contains(string(raw), `"id":"kid_row:PROJ-102"`) {
		t.Fatalf("expected open filter to exclude done PROJ-101 and include PROJ-102: %s", string(raw))
	}

	// 5. Comments default to newest-first ("最新评论" before "最早评论") and toggle works.
	sendEv(9, "op-tab-cm", vr.ViewVersion, "detail_tab", "select", `{"id":"comments"}`)
	vr = getView(10)
	raw, _ = json.Marshal(vr)
	if strings.Index(string(raw), "最新评论") > strings.Index(string(raw), "最早评论") {
		t.Fatalf("expected newest comment first by default: %s", string(raw))
	}
	sendEv(11, "op-cm-order", vr.ViewVersion, "comments_order_toggle", "activate", "")
	vr = getView(12)
	raw, _ = json.Marshal(vr)
	if strings.Index(string(raw), "最早评论") > strings.Index(string(raw), "最新评论") {
		t.Fatalf("expected oldest comment first after toggle: %s", string(raw))
	}

	// 6. Selecting required-field transition opens inline form; filling & confirming submits resolution.
	sendEv(13, "op-tr-open", vr.ViewVersion, "status_select", "change", `{"value":"tr:31"}`)
	vr = getView(14)
	raw, _ = json.Marshal(vr)
	if !strings.Contains(string(raw), "tr_form_card") || !strings.Contains(string(raw), "tr_field:resolution") {
		t.Fatalf("expected inline transition form card: %s", string(raw))
	}
	sendEv(15, "op-tr-sel", vr.ViewVersion, "tr_field:resolution", "change", `{"value":"Done"}`)
	vr = getView(16)
	sendEv(17, "op-tr-confirm", vr.ViewVersion, "tr_confirm", "activate", "")
	vr = getView(18)
	mu.Lock()
	resID := gotResolutionID
	mu.Unlock()
	if resID != "10000" {
		t.Fatalf("expected resolution ID 10000 submitted, got %q", resID)
	}
	raw, _ = json.Marshal(vr)
	if !strings.Contains(string(raw), "dismiss_notice") {
		t.Fatalf("expected dismissible notice banner after transition: %s", string(raw))
	}

	// 7. Dismiss notice banner clears it.
	sendEv(19, "op-dismiss", vr.ViewVersion, "dismiss_notice", "activate", "")
	vr = getView(20)
	raw, _ = json.Marshal(vr)
	if strings.Contains(string(raw), "dismiss_notice") {
		t.Fatalf("expected notice banner to disappear after dismiss: %s", string(raw))
	}

	// 8. Switching to PROJ-102 clears previous issue's new_child_summary draft.
	sendEv(21, "op-tab-ov", vr.ViewVersion, "detail_tab", "select", `{"id":"overview"}`)
	vr = getView(22)
	sendEv(23, "op-switch-102", vr.ViewVersion, "kid_open:PROJ-102", "activate", "")
	vr = getView(24)
	raw, _ = json.Marshal(vr)
	if strings.Contains(string(raw), "draft child") {
		t.Fatalf("expected draft input from PROJ-100 to be cleared on switch to PROJ-102: %s", string(raw))
	}
}

func TestJiraWorkspaceAsyncOpenWithEventsCapability(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			io.WriteString(w, `{"issues":[{"key":"PROJ-100","fields":{"summary":"异步工单","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100":
			io.WriteString(w, `{"key":"PROJ-100","fields":{"summary":"异步工单","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}`)
		case strings.HasSuffix(r.URL.Path, "/transitions"):
			io.WriteString(w, `{"transitions":[]}`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := godeplugin.NewServer(outW, p)
	if err := srv.RegisterSurface(jiraWorkspacePanelID, p, godeplugin.SurfaceOptions{
		Panel: true, Native: true, WebView: true, Widgets: true,
	}); err != nil {
		t.Fatalf("RegisterSurface: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, inR) }()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		_ = outR.Close()
		<-done
	})

	br := bufio.NewReader(outR)
	invalidated := make(chan struct{}, 8)
	responses := make(chan godeplugin.RPCMessage, 16)
	go func() {
		for {
			raw, err := godeplugin.ReadMessage(br)
			if err != nil {
				close(responses)
				return
			}
			var msg godeplugin.RPCMessage
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			if len(msg.ID) == 0 {
				if msg.Method == godeplugin.MethodSurfaceInvalidate {
					select {
					case invalidated <- struct{}{}:
					default:
					}
				}
				continue
			}
			responses <- msg
		}
	}()

	call := func(id int, method string, params any) godeplugin.RPCMessage {
		t.Helper()
		rawParams, _ := json.Marshal(params)
		rawID, _ := json.Marshal(id)
		if err := godeplugin.WriteMessage(inW, godeplugin.RPCMessage{
			JSONRPC: "2.0", ID: rawID, Method: method, Params: rawParams,
		}); err != nil {
			t.Fatalf("WriteMessage(%s): %v", method, err)
		}
		msg, ok := <-responses
		if !ok {
			t.Fatalf("closed while waiting for %s", method)
		}
		if msg.Error != nil {
			t.Fatalf("RPC %s error %d: %s", method, msg.Error.Code, msg.Error.Message)
		}
		return msg
	}

	call(1, godeplugin.MethodInitialize, godeplugin.InitParams{
		ProtocolVersion: godeplugin.ProtocolVersion,
		HostCapabilities: []string{
			godeplugin.CapabilitySurface,
			godeplugin.CapabilityPanel,
			godeplugin.CapabilityNative,
			godeplugin.CapabilityProviders,
			godeplugin.CapabilityWidgets,
			godeplugin.CapabilityEvents,
		},
		Config:  map[string]string{"authMode": "api_token", "siteURL": p.siteURL, "email": "dev@example.com"},
		Secrets: map[string]string{"apiToken": "tok"},
	})
	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	call(2, godeplugin.MethodSurfaceOpen, godeplugin.OpenRequest{
		SessionID: "async-1", ProviderID: jiraWorkspacePanelID, Mode: "panel", Renderer: "native", RenderCapabilities: &caps,
	})

	// First view returns immediately with ViewVersion == 1 even while async load runs.
	m1 := call(3, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{SessionID: "async-1", ViewID: "main"})
	var vr1 godeplugin.ViewResult
	if err := json.Unmarshal(m1.Result, &vr1); err != nil || vr1.ViewVersion != 1 {
		t.Fatalf("expected ViewVersion=1 on async open, got %+v err=%v", vr1, err)
	}
	raw1, _ := json.Marshal(vr1)
	if strings.Contains(string(raw1), "异步工单") {
		return
	}

	// Wait for host invalidation notification when the first view rendered before load finished.
	select {
	case <-invalidated:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for surface/invalidate after async open")
	case <-t.Context().Done():
	}

	m2 := call(4, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{SessionID: "async-1", ViewID: "main"})
	var vr2 godeplugin.ViewResult
	if err := json.Unmarshal(m2.Result, &vr2); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(vr2)
	if !strings.Contains(string(raw), "异步工单") {
		t.Fatalf("expected loaded issue after invalidation, got: %s", string(raw))
	}
}

func TestJiraWorkspaceStaleSelectAndLongFieldsValidation(t *testing.T) {
	longSummary := strings.Repeat("超长标题🚀", 60) // > 512 bytes
	longLabel := strings.Repeat("超长标签", 25)    // > 64 bytes

	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			io.WriteString(w, `{"issues":[{"key":"PROJ-100","fields":{"summary":"工单A","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-100":
			io.WriteString(w, `{"key":"PROJ-100","fields":{"summary":`+jsonQuote(longSummary)+`,"labels":["",`+jsonQuote(longLabel)+`,"backend"],"issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}`)
		case r.URL.Path == "/rest/api/3/issue/PROJ-200":
			io.WriteString(w, `{"key":"PROJ-200","fields":{"summary":"工单B","issuetype":{"name":"Story"},"status":{"name":"待办","statusCategory":{"key":"new"}}}}`)
		case strings.HasSuffix(r.URL.Path, "/transitions"):
			io.WriteString(w, `{"transitions":[]}`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	sessIface, _, err := p.Open(t.Context(), godeplugin.OpenRequest{
		SessionID:  "stale-1",
		ProviderID: jiraWorkspacePanelID,
		Mode:       "panel",
		Renderer:   "native",
		RenderCapabilities: &godeplugin.CapabilityList{
			godeplugin.CapabilityNative,
			godeplugin.CapabilityWidgets,
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess := sessIface.(*jiraWorkspaceSession)
	defer sess.Close(t.Context())

	// View with >512B summary and >64B label + leading empty label MUST validate cleanly.
	vr, err := sess.View(t.Context(), godeplugin.ViewRequest{SessionID: "stale-1", ViewID: "main"})
	if err != nil {
		t.Fatalf("View failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(vr, "native", []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
		t.Fatalf("ValidateSurfaceViewWithCapabilities failed on long fields: %v", err)
	}
	raw, _ := json.Marshal(vr)
	if !strings.Contains(string(raw), "backend") {
		t.Fatalf("expected non-empty label after blank label to be rendered: %s", string(raw))
	}

	// Stale selectIssueForSeq with an older sequence number MUST NOT overwrite PROJ-200.
	seqOld := sess.nextSelectSeq()
	seqNew := sess.nextSelectSeq()
	if err := sess.selectIssueForSeq(t.Context(), "PROJ-200", seqNew); err != nil {
		t.Fatalf("select PROJ-200 failed: %v", err)
	}
	if err := sess.selectIssueForSeq(t.Context(), "PROJ-100", seqOld); err != nil {
		t.Fatalf("stale select PROJ-100 returned unexpected err: %v", err)
	}
	sess.mu.Lock()
	gotActive := sess.activeKey
	sess.mu.Unlock()
	if gotActive != "PROJ-200" {
		t.Fatalf("stale select overwrote activeKey: got %q, want PROJ-200", gotActive)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
