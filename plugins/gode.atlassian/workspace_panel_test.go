package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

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
