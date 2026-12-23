package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func newTestWorkspaceSession(p *AtlassianPlugin) *jiraWorkspaceSession {
	return &jiraWorkspaceSession{
		plugin:       p,
		id:           "ws-test",
		renderer:     "native",
		hasWidgets:   true,
		viewVersions: map[string]uint64{"v1": 1},
		viewDirty:    map[string]bool{},
	}
}

func TestTransitionNeedsPrompt(t *testing.T) {
	mustDecode := func(raw string) JiraTransition {
		t.Helper()
		var tr JiraTransition
		if err := json.Unmarshal([]byte(raw), &tr); err != nil {
			t.Fatalf("unmarshal transition: %v", err)
		}
		return tr
	}

	t.Run("required field triggers prompt", func(t *testing.T) {
		tr := mustDecode(`{
			"id":"21","name":"解决","to":{"name":"已解决"},
			"fields":{"resolution":{"name":"解决方案","required":true,"schema":{"type":"resolution"}}}
		}`)
		if !transitionNeedsPrompt(tr) {
			t.Fatal("expected transition with required field to need prompt")
		}
	})

	t.Run("resolution and task category validator triggers prompt even when required is false", func(t *testing.T) {
		tr := mustDecode(`{
			"id":"31","name":"完成工作","to":{"name":"已完成","statusCategory":{"key":"done"}},
			"fields":{
				"resolution":{"name":"解决方案","required":false,"schema":{"type":"resolution"}},
				"customfield_77777":{"name":"任务分类","required":false,"schema":{"type":"option-with-child"}}
			}
		}`)
		if !transitionNeedsPrompt(tr) {
			t.Fatal("expected resolution+任务分类 validator to trigger prompt")
		}
	})

	t.Run("done status category and task category validator triggers prompt", func(t *testing.T) {
		tr := mustDecode(`{
			"id":"32","name":"关闭","to":{"name":"已关闭","statusCategory":{"key":"done"}},
			"fields":{
				"customfield_77777":{"name":"任务分类","required":false,"schema":{"type":"option"}}
			}
		}`)
		if !transitionNeedsPrompt(tr) {
			t.Fatal("expected done status category + 任务分类 to trigger prompt")
		}
	})

	t.Run("unrelated screen with optional task category does not trigger prompt", func(t *testing.T) {
		tr := mustDecode(`{
			"id":"71","name":"开始处理","to":{"name":"进行中","statusCategory":{"key":"indeterminate"}},
			"fields":{
				"customfield_88":{"name":"任务分类","required":false,"schema":{"type":"option-with-child"}},
				"duedate":{"name":"截止日期","required":false,"schema":{"type":"date"}}
			}
		}`)
		if transitionNeedsPrompt(tr) {
			t.Fatal("expected non-resolution optional fields not to trigger prompt")
		}
	})

	t.Run("simple transition without fields does not trigger prompt", func(t *testing.T) {
		tr := mustDecode(plainTransition)
		if transitionNeedsPrompt(tr) {
			t.Fatal("expected simple transition not to trigger prompt")
		}
	})
}

func TestPendingTransitionCloneDeepCopy(t *testing.T) {
	var nilPT *wsPendingTransition
	if nilPT.clone() != nil {
		t.Fatal("nil clone should return nil")
	}

	orig := &wsPendingTransition{
		IssueKey:       "ABC-1",
		TransitionID:   "31",
		TransitionName: "完成工作",
		ToName:         "已完成",
		Inputs: []transitionInput{
			{
				PromptFormField: godeplugin.PromptFormField{
					Key:     "customfield_77777",
					Label:   "任务分类",
					Type:    "enum",
					Options: []string{"开发 / 开发&自测"},
				},
				choices: map[string]transitionChoice{
					"开发 / 开发&自测": {ID: "90", Child: &transitionChoice{ID: "91"}},
				},
			},
		},
		Values: map[string]string{"customfield_77777": "开发 / 开发&自测"},
	}

	cp := orig.clone()
	cp.Values["customfield_77777"] = "已修改"
	cp.Inputs[0].Options[0] = "已修改"
	ch := cp.Inputs[0].choices["开发 / 开发&自测"]
	ch.Child.ID = "999"

	if orig.Values["customfield_77777"] != "开发 / 开发&自测" {
		t.Fatalf("Values mutated through clone: %v", orig.Values)
	}
	if orig.Inputs[0].Options[0] != "开发 / 开发&自测" {
		t.Fatalf("Options mutated through clone: %v", orig.Inputs[0].Options)
	}
	if orig.Inputs[0].choices["开发 / 开发&自测"].Child.ID != "91" {
		t.Fatalf("choice child mutated through clone: %+v", orig.Inputs[0].choices["开发 / 开发&自测"])
	}
}

func TestBeginTransitionOpensFormOrExecutesDirectly(t *testing.T) {
	t.Run("opens inline form when required inputs exist", func(t *testing.T) {
		var postCalls atomic.Int32
		p := transitionFixture(t, plainTransition+","+completionScreen, "null", func(w http.ResponseWriter, r *http.Request) {
			postCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		})
		cl, _, _ := p.getClient()
		s := newTestWorkspaceSession(p)
		s.errMsg = "old error"
		s.notice = "old notice"

		opened, err := s.beginTransition(t.Context(), cl, "abc-1", "31")
		if err != nil {
			t.Fatalf("beginTransition failed: %v", err)
		}
		if !opened {
			t.Fatal("expected inline form to open")
		}
		if postCalls.Load() != 0 {
			t.Fatalf("expected no POST when opening form, got %d", postCalls.Load())
		}

		s.mu.Lock()
		pt := s.pendingTransition.clone()
		errMsg := s.errMsg
		notice := s.notice
		dirty := s.viewDirty["v1"]
		s.mu.Unlock()

		if errMsg != "" || notice != "" {
			t.Fatalf("expected errMsg/notice cleared, got err=%q notice=%q", errMsg, notice)
		}
		if !dirty {
			t.Fatal("expected views marked dirty")
		}
		if pt == nil || pt.IssueKey != "ABC-1" || pt.TransitionID != "31" || pt.TransitionName != "完成工作" || pt.ToName != "已完成" {
			t.Fatalf("unexpected pending transition: %+v", pt)
		}
		if len(pt.Inputs) != 2 || pt.Inputs[0].Key != "resolution" || pt.Inputs[1].Key != "customfield_77777" {
			t.Fatalf("unexpected inputs: %+v", pt.Inputs)
		}
		if pt.Values["resolution"] != "" || pt.Values["customfield_77777"] != "" || len(pt.Values) != 2 {
			t.Fatalf("expected empty initial values for both inputs, got %v", pt.Values)
		}
	})

	t.Run("executes directly when no inputs are needed", func(t *testing.T) {
		var postCalls atomic.Int32
		p := transitionFixture(t, plainTransition+","+completionScreen, "null", transitionPost(t, `{"transition":{"id":"11"}}`, &postCalls))
		cl, _, _ := p.getClient()
		s := newTestWorkspaceSession(p)
		s.pendingTransition = &wsPendingTransition{IssueKey: "ABC-1", TransitionID: "31"}

		opened, err := s.beginTransition(t.Context(), cl, "ABC-1", "11")
		if err != nil {
			t.Fatalf("beginTransition failed: %v", err)
		}
		if opened {
			t.Fatal("expected direct transition without opening form")
		}
		if postCalls.Load() != 1 {
			t.Fatalf("expected 1 POST call, got %d", postCalls.Load())
		}
		s.mu.Lock()
		pending := s.pendingTransition
		s.mu.Unlock()
		if pending != nil {
			t.Fatalf("expected pendingTransition cleared, got %+v", pending)
		}
	})

	t.Run("validates issue key, transition id, and availability", func(t *testing.T) {
		p := transitionFixture(t, plainTransition, "null", nil)
		cl, _, _ := p.getClient()
		s := newTestWorkspaceSession(p)

		if opened, err := s.beginTransition(t.Context(), cl, "bad-key", "11"); err == nil || opened {
			t.Fatalf("expected invalid key error, got opened=%v err=%v", opened, err)
		}
		if opened, err := s.beginTransition(t.Context(), cl, "ABC-1", ""); err == nil || opened {
			t.Fatalf("expected empty transition ID error, got opened=%v err=%v", opened, err)
		}
		if opened, err := s.beginTransition(t.Context(), cl, "ABC-1", "999"); err == nil || opened || !strings.Contains(err.Error(), "该状态转换已不可用，请刷新工单后重试") {
			t.Fatalf("expected unavailable transition error, got opened=%v err=%v", opened, err)
		}
	})
}

func TestSetAndSubmitPendingTransition(t *testing.T) {
	var postCalls atomic.Int32
	p := transitionFixture(
		t,
		completionScreen,
		"null",
		transitionPost(t, `{"transition":{"id":"31"},"fields":{"resolution":{"id":"4"},"customfield_77777":{"id":"93","child":{"id":"94"}}}}`, &postCalls),
	)
	cl, _, _ := p.getClient()
	s := newTestWorkspaceSession(p)

	// Submitting when nothing is pending fails cleanly.
	if key, err := s.submitPendingTransition(t.Context(), cl); err == nil || key != "" || !strings.Contains(err.Error(), "当前没有待确认的状态变更") {
		t.Fatalf("expected no-pending error, got key=%q err=%v", key, err)
	}

	opened, err := s.beginTransition(t.Context(), cl, "ABC-1", "31")
	if err != nil || !opened {
		t.Fatalf("beginTransition: opened=%v err=%v", opened, err)
	}

	// Missing all fields must fail without calling Jira POST.
	if key, err := s.submitPendingTransition(t.Context(), cl); err == nil || key != "ABC-1" || !strings.Contains(err.Error(), "请填写") || postCalls.Load() != 0 {
		t.Fatalf("expected missing-field error, got key=%q err=%v posts=%d", key, err, postCalls.Load())
	}

	// Set first enum field; verify return value isSelect == true.
	if !s.setPendingTransitionField("resolution", "完成") {
		t.Fatal("expected resolution enum field to return isSelect=true")
	}
	// Unknown field key must be ignored and return false.
	if s.setPendingTransitionField("unknown_field", "foo") {
		t.Fatal("expected unknown field to return false")
	}

	// Still missing cascading classification field.
	if key, err := s.submitPendingTransition(t.Context(), cl); err == nil || key != "ABC-1" || !strings.Contains(err.Error(), "任务分类") || postCalls.Load() != 0 {
		t.Fatalf("expected missing 任务分类 error, got key=%q err=%v posts=%d", key, err, postCalls.Load())
	}

	// Selecting placeholder resets to unselected and still fails validation.
	if !s.setPendingTransitionField("customfield_77777", wsTransitionUnselectedID) {
		t.Fatal("expected enum placeholder reset to return isSelect=true")
	}
	if _, err := s.submitPendingTransition(t.Context(), cl); err == nil || !strings.Contains(err.Error(), "任务分类") || postCalls.Load() != 0 {
		t.Fatalf("expected placeholder to fail validation, got err=%v posts=%d", err, postCalls.Load())
	}

	// Set valid cascading option "一级 / 二级" ("测试 / 其他") and submit.
	if !s.setPendingTransitionField("customfield_77777", "测试 / 其他") {
		t.Fatal("expected customfield_77777 enum field to return isSelect=true")
	}
	key, err := s.submitPendingTransition(t.Context(), cl)
	if err != nil || key != "ABC-1" || postCalls.Load() != 1 {
		t.Fatalf("submitPendingTransition failed: key=%q err=%v posts=%d", key, err, postCalls.Load())
	}
	s.mu.Lock()
	remaining := s.pendingTransition
	s.mu.Unlock()
	if remaining != nil {
		t.Fatalf("expected pendingTransition cleared after submit, got %+v", remaining)
	}
}

func TestSetPendingTransitionFieldInputAndCancel(t *testing.T) {
	s := newTestWorkspaceSession(nil)
	s.pendingTransition = &wsPendingTransition{
		IssueKey:       "ABC-2",
		TransitionID:   "41",
		TransitionName: "延期",
		ToName:         "已延期",
		Inputs: []transitionInput{
			{PromptFormField: godeplugin.PromptFormField{Key: "duedate", Label: "截止日期", Type: "string", Placeholder: "YYYY-MM-DD", Required: true}},
		},
		Values: map[string]string{"duedate": ""},
	}

	if isSelect := s.setPendingTransitionField("duedate", "2026-12-31"); isSelect {
		t.Fatal("expected text input field to return isSelect=false")
	}
	s.mu.Lock()
	got := s.pendingTransition.Values["duedate"]
	s.mu.Unlock()
	if got != "2026-12-31" {
		t.Fatalf("expected duedate updated to 2026-12-31, got %q", got)
	}

	s.cancelPendingTransition()
	s.mu.Lock()
	pt := s.pendingTransition
	dirty := s.viewDirty["v1"]
	s.mu.Unlock()
	if pt != nil {
		t.Fatalf("expected pendingTransition nil after cancel, got %+v", pt)
	}
	if !dirty {
		t.Fatal("expected views marked dirty after cancel")
	}
}

func TestRenderInlineTransitionCardValidationAndEvents(t *testing.T) {
	pt := &wsPendingTransition{
		IssueKey:       "ABC-1",
		TransitionID:   "31",
		TransitionName: "完成工作",
		ToName:         "已完成",
		Inputs: []transitionInput{
			{
				PromptFormField: godeplugin.PromptFormField{
					Key:      "resolution",
					Label:    "解决方案",
					Type:     "enum",
					Options:  []string{"完成", "重复提交"},
					Required: true,
				},
			},
			{
				PromptFormField: godeplugin.PromptFormField{
					Key:      "customfield_77777",
					Label:    "任务分类",
					Type:     "enum",
					Options:  []string{"开发 / 开发&自测", "测试 / 其他", "设计"},
					Required: true,
				},
			},
			{
				PromptFormField: godeplugin.PromptFormField{
					Key:         "duedate",
					Label:       "截止日期",
					Type:        "string",
					Placeholder: "YYYY-MM-DD",
					Required:    true,
				},
			},
			{
				PromptFormField: godeplugin.PromptFormField{
					Key:      "note",
					Label:    "备注",
					Type:     "string",
					Required: true,
				},
			},
		},
		Values: map[string]string{
			"resolution":        "",
			"customfield_77777": "测试 / 其他",
			"duedate":           "",
			"note":              "完成联调",
		},
	}

	card := renderInlineTransitionCard(pt)
	if card.ID != "tr_form_card" || card.Type != "card" || card.Props.Card == nil {
		t.Fatalf("unexpected card header: %+v", card)
	}
	if card.Props.Card.Title != "补充必填项：完成工作 → 已完成" {
		t.Fatalf("unexpected title: %q", card.Props.Card.Title)
	}
	if card.Props.Card.Subtitle != "ABC-1 · 填写后点击确认变更" {
		t.Fatalf("unexpected subtitle: %q", card.Props.Card.Subtitle)
	}

	// Verify unselected enum uses valid placeholder option and selected enum preserves value.
	resNode := card.Children[0]
	if resNode.ID != "tr_field:resolution" || resNode.Type != "select" || resNode.Props.Value != wsTransitionUnselectedID {
		t.Fatalf("unexpected resolution node: %+v", resNode)
	}
	if len(resNode.Props.Options) != 3 || resNode.Props.Options[0].ID != wsTransitionUnselectedID || resNode.Props.Options[0].Title != "请选择 解决方案…" {
		t.Fatalf("unexpected resolution options: %+v", resNode.Props.Options)
	}
	catNode := card.Children[1]
	if catNode.ID != "tr_field:customfield_77777" || catNode.Props.Value != "测试 / 其他" {
		t.Fatalf("unexpected category node: %+v", catNode)
	}
	dueNode := card.Children[2]
	if dueNode.ID != "tr_field:duedate" || dueNode.Type != "input" || dueNode.Props.Placeholder != "YYYY-MM-DD" {
		t.Fatalf("unexpected duedate node: %+v", dueNode)
	}
	noteNode := card.Children[3]
	if noteNode.ID != "tr_field:note" || noteNode.Type != "input" || noteNode.Props.Placeholder != "请输入 备注…" || noteNode.Props.Value != "完成联调" {
		t.Fatalf("unexpected note node: %+v", noteNode)
	}

	root := &godeplugin.Node{
		ID:       "workspace",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 12, Gap: 10},
		Children: []godeplugin.Node{card},
	}

	caps := []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	view := godeplugin.ViewResult{ViewVersion: 1, Root: root}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(view, "native", caps); err != nil {
		t.Fatalf("ValidateSurfaceViewWithCapabilities failed: %v", err)
	}

	// Verify every interactive node's declared event passes ValidateEvent.
	validEvents := []godeplugin.EventRequest{
		{NodeID: "tr_field:resolution", Type: "change", Payload: json.RawMessage(`{"value":"完成"}`)},
		{NodeID: "tr_field:resolution", Type: "change", Payload: json.RawMessage(`{"value":"` + wsTransitionUnselectedID + `"}`)},
		{NodeID: "tr_field:customfield_77777", Type: "change", Payload: json.RawMessage(`{"value":"开发 / 开发&自测"}`)},
		{NodeID: "tr_field:duedate", Type: "change", Payload: json.RawMessage(`{"value":"2026-12-31"}`)},
		{NodeID: "tr_field:note", Type: "change", Payload: json.RawMessage(`{"value":"更新说明"}`)},
		{NodeID: "tr_confirm", Type: "activate", Payload: json.RawMessage(`{}`)},
		{NodeID: "tr_cancel", Type: "activate", Payload: json.RawMessage(`{}`)},
	}
	for _, ev := range validEvents {
		if err := godeplugin.ValidateEvent(root, ev, false); err != nil {
			t.Errorf("ValidateEvent(%s, %s, %s) failed: %v", ev.NodeID, ev.Type, string(ev.Payload), err)
		}
	}

	// Verify an undeclared option on select is rejected by ValidateEvent.
	badEv := godeplugin.EventRequest{
		NodeID:  "tr_field:resolution",
		Type:    "change",
		Payload: json.RawMessage(`{"value":"不存在"}`),
	}
	if err := godeplugin.ValidateEvent(root, badEv, false); err == nil {
		t.Fatal("expected ValidateEvent to reject unknown select option")
	}

	// Verify action row IDs and order.
	actions := card.Children[len(card.Children)-1]
	if actions.ID != "tr_form_actions" || actions.Type != "row" || actions.Props.Gap != 6 {
		t.Fatalf("unexpected actions row: %+v", actions)
	}
	var btnIDs []string
	for _, b := range actions.Children {
		btnIDs = append(btnIDs, b.ID)
	}
	if !slices.Equal(btnIDs, []string{"tr_confirm", "tr_cancel"}) {
		t.Fatalf("unexpected action button IDs: %v", btnIDs)
	}
}

func TestDelayedTransitionUndoCommitReplaceAndClose(t *testing.T) {
	var mu sync.Mutex
	var posted []string
	currentStatus := "待办"

	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"张三"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			io.WriteString(w, `{"issues":[{"key":"YAAS-101","fields":{"summary":"字段核对","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"待办","statusCategory":{"key":"new"}}}}],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-101":
			mu.Lock()
			st := currentStatus
			mu.Unlock()
			io.WriteString(w, `{"key":"YAAS-101","fields":{"summary":"字段核对","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"`+st+`","statusCategory":{"key":"new"}}}}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-101/transitions" && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[{"id":"21","name":"开始工作","to":{"name":"正在进行","statusCategory":{"key":"indeterminate"}}},{"id":"22","name":"挂起","to":{"name":"已挂起","statusCategory":{"key":"new"}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-101/transitions" && r.Method == http.MethodPost:
			var body struct {
				Transition struct {
					ID string `json:"id"`
				} `json:"transition"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			posted = append(posted, body.Transition.ID)
			if body.Transition.ID == "21" {
				currentStatus = "正在进行"
			} else if body.Transition.ID == "22" {
				currentStatus = "已挂起"
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/3/issue/YAAS-101/remotelink":
			io.WriteString(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	p.SetServer(godeplugin.NewServer(io.Discard, p))
	p.mu.Lock()
	p.hasEvents = true
	p.mu.Unlock()
	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets, godeplugin.CapabilityEvents}
	sessIface, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "delay-1",
		ProviderID:         jiraWorkspacePanelID,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &caps,
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sess := sessIface.(*jiraWorkspaceSession)
	sess.mu.Lock()
	sess.transitionDelay = 160 * time.Millisecond
	sess.transitionTick = 40 * time.Millisecond
	sess.mu.Unlock()
	// Wait for initial async load to settle.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sess.mu.Lock()
		ready := sess.activeIssue != nil && len(sess.activeIssue.Transitions) == 2
		sess.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	readValidView := func() godeplugin.ViewResult {
		t.Helper()
		vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "delay-1", ViewID: "main"})
		if err != nil {
			t.Fatalf("View: %v", err)
		}
		if err := godeplugin.ValidateViewWithCapabilities(vr, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets, godeplugin.CapabilityEvents}); err != nil {
			t.Fatalf("ValidateViewWithCapabilities: %v", err)
		}
		return vr
	}
	getPosted := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(posted)
	}

	// 1. Selecting status schedules delayed transition; zero POSTs sent yet.
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-sel-21", NodeID: "status_select", Type: "change",
		Payload: json.RawMessage(`{"value":"tr:21"}`),
	}); err != nil {
		t.Fatalf("status_select tr:21: %v", err)
	}
	vr := readValidView()
	if findWidgetNode(vr.Root, "pending_commit_bar") == nil || findWidgetNode(vr.Root, "tr_undo") == nil || findWidgetNode(vr.Root, "tr_commit_now") == nil {
		t.Fatalf("expected pending_commit_bar with undo/commit buttons")
	}
	if len(getPosted()) != 0 {
		t.Fatalf("expected 0 POSTs during grace window, got %v", getPosted())
	}

	// 2. Clicking undo cancels timer; waiting past delay sends zero POSTs.
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-undo", NodeID: "tr_undo", Type: "activate",
	}); err != nil {
		t.Fatalf("tr_undo: %v", err)
	}
	vr = readValidView()
	if findWidgetNode(vr.Root, "pending_commit_bar") != nil {
		t.Fatal("expected pending_commit_bar cleared after undo")
	}
	time.Sleep(240 * time.Millisecond)
	if len(getPosted()) != 0 {
		t.Fatalf("expected 0 POSTs after undo, got %v", getPosted())
	}

	// 3. Selecting tr:21 then immediately tr:22 replaces pending transition; only tr:22 commits on expiry.
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-sel-21b", NodeID: "status_select", Type: "change",
		Payload: json.RawMessage(`{"value":"tr:21"}`),
	})
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-sel-22", NodeID: "status_select", Type: "change",
		Payload: json.RawMessage(`{"value":"tr:22"}`),
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sess.mu.Lock()
		idle := !sess.mutating && sess.delayedTransition == nil
		sess.mu.Unlock()
		if len(getPosted()) >= 1 && idle {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := getPosted(); !slices.Equal(got, []string{"22"}) {
		t.Fatalf("expected only replacement transition 22 committed, got %v", got)
	}

	// 4. Selecting tr:21 and clicking tr_commit_now commits immediately.
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-sel-21c", NodeID: "status_select", Type: "change",
		Payload: json.RawMessage(`{"value":"tr:21"}`),
	})
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-now", NodeID: "tr_commit_now", Type: "activate",
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(getPosted()) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := getPosted(); !slices.Equal(got, []string{"22", "21"}) {
		t.Fatalf("expected immediate commit 21, got %v", got)
	}

	// 5. Closing session cancels pending delayed transition without committing!
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "delay-1", ViewID: "main", OpID: "op-sel-close", NodeID: "status_select", Type: "change",
		Payload: json.RawMessage(`{"value":"tr:22"}`),
	})
	_ = sess.Close(context.Background())
	time.Sleep(240 * time.Millisecond)
	if got := getPosted(); !slices.Equal(got, []string{"22", "21"}) {
		t.Fatalf("expected Close() to discard pending delayed transition, got %v", got)
	}
}

func TestSiblingInlineStatusTransitionAndRequiredFields(t *testing.T) {
	var mu sync.Mutex
	var postedKeys []string
	var postedRes string
	sib84Status := "待办"
	sib85Status := "待办"

	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			io.WriteString(w, `{"accountId":"acc-1","displayName":"Chuan Zhang"}`)
		case r.URL.Path == "/rest/api/3/search/jql":
			q := r.URL.Query().Get("jql")
			if bodyBytes, err := io.ReadAll(r.Body); err == nil && len(bodyBytes) > 0 {
				q += " " + string(bodyBytes)
			}
			if strings.Contains(q, "parent =") || strings.Contains(q, "parent=") {
				mu.Lock()
				s84, s85 := sib84Status, sib85Status
				mu.Unlock()
				io.WriteString(w, `{"issues":[`+
					`{"key":"YAAS-25083","fields":{"summary":"T0.2 核对","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"正在进行","statusCategory":{"key":"indeterminate"}},"assignee":{"accountId":"acc-1","displayName":"Chuan Zhang"}}},`+
					`{"key":"YAAS-25084","fields":{"summary":"T0.3 上传","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"`+s84+`","statusCategory":{"key":"new"}},"assignee":{"accountId":"acc-1","displayName":"Chuan Zhang"}}},`+
					`{"key":"YAAS-25085","fields":{"summary":"T1.2 Token","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"`+s85+`","statusCategory":{"key":"new"}},"assignee":{"accountId":"acc-1","displayName":"Chuan Zhang"}}}`+
					`],"isLast":true}`)
				return
			}
			io.WriteString(w, `{"issues":[{"key":"YAAS-25083","fields":{"summary":"T0.2 核对","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"正在进行","statusCategory":{"key":"indeterminate"}}}}],"isLast":true}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25083":
			io.WriteString(w, `{"key":"YAAS-25083","fields":{"summary":"T0.2 核对","issuetype":{"name":"Sub-task","subtask":true},"parent":{"key":"YAAS-24526","fields":{"summary":"Stream 通知","issuetype":{"name":"Story"}}},"status":{"name":"正在进行","statusCategory":{"key":"indeterminate"}}}}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25085":
			io.WriteString(w, `{"key":"YAAS-25085","fields":{"summary":"T1.2 Token","resolution":null}}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25083/remotelink", r.URL.Path == "/rest/api/3/issue/YAAS-24526/remotelink":
			io.WriteString(w, `[]`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25083/transitions":
			io.WriteString(w, `{"transitions":[]}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25084/transitions" && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[{"id":"21","name":"开始工作","to":{"name":"正在进行","statusCategory":{"key":"indeterminate"}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25084/transitions" && r.Method == http.MethodPost:
			mu.Lock()
			postedKeys = append(postedKeys, "YAAS-25084")
			sib84Status = "正在进行"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25085/transitions" && r.Method == http.MethodGet:
			io.WriteString(w, `{"transitions":[{"id":"31","name":"完成","to":{"name":"已完成","statusCategory":{"key":"done"}},"fields":{"resolution":{"name":"解决方案","required":true,"schema":{"type":"resolution"},"allowedValues":[{"id":"10000","name":"Done"}]}}}]}`)
		case r.URL.Path == "/rest/api/3/issue/YAAS-25085/transitions" && r.Method == http.MethodPost:
			var body struct {
				Fields struct {
					Resolution struct {
						ID string `json:"id"`
					} `json:"resolution"`
				} `json:"fields"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			postedKeys = append(postedKeys, "YAAS-25085")
			postedRes = body.Fields.Resolution.ID
			sib85Status = "已完成"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/wiki/rest/api/search":
			io.WriteString(w, `{"results":[]}`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	sessIface, _, err := p.Open(context.Background(), godeplugin.OpenRequest{
		SessionID:          "sib-tr-1",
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

	readValid := func() godeplugin.ViewResult {
		t.Helper()
		vr, err := sess.View(context.Background(), godeplugin.ViewRequest{SessionID: "sib-tr-1", ViewID: "main"})
		if err != nil {
			t.Fatalf("View: %v", err)
		}
		if err := godeplugin.ValidateViewWithCapabilities(vr, []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}); err != nil {
			t.Fatalf("ValidateViewWithCapabilities: %v", err)
		}
		return vr
	}

	// 1. Open inline transition picker on sibling YAAS-25084 and execute simple transition.
	vr := readValid()
	if findWidgetNode(vr.Root, "sib_tr_pick:YAAS-25084") == nil {
		t.Fatal("expected sib_tr_pick:YAAS-25084 button in siblings card")
	}
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "sib-tr-1", ViewID: "main", OpID: "op-pick-84", NodeID: "sib_tr_pick:YAAS-25084", Type: "activate",
	}); err != nil {
		t.Fatalf("pick YAAS-25084: %v", err)
	}
	vr = readValid()
	if findWidgetNode(vr.Root, "sib_tr_bar:YAAS-25084") == nil || findWidgetNode(vr.Root, "sib_tr:YAAS-25084:21") == nil {
		t.Fatal("expected inline sib_tr_bar:YAAS-25084 with option sib_tr:YAAS-25084:21")
	}
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "sib-tr-1", ViewID: "main", OpID: "op-exec-84", NodeID: "sib_tr:YAAS-25084:21", Type: "activate",
	}); err != nil {
		t.Fatalf("exec YAAS-25084 transition: %v", err)
	}
	_ = readValid()

	// 2. Open inline transition picker on sibling YAAS-25085 with required field -> opens tr_form_card -> submit.
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "sib-tr-1", ViewID: "main", OpID: "op-pick-85", NodeID: "sib_tr_pick:YAAS-25085", Type: "activate",
	}); err != nil {
		t.Fatalf("pick YAAS-25085: %v", err)
	}
	_ = readValid()
	if _, err := sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "sib-tr-1", ViewID: "main", OpID: "op-exec-85", NodeID: "sib_tr:YAAS-25085:31", Type: "activate",
	}); err != nil {
		t.Fatalf("exec YAAS-25085 transition: %v", err)
	}
	vr = readValid()
	if findWidgetNode(vr.Root, "tr_form_card") == nil || findWidgetNode(vr.Root, "tr_field:resolution") == nil {
		t.Fatal("expected tr_form_card for required-field sibling transition")
	}
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "sib-tr-1", ViewID: "main", OpID: "op-res-85", NodeID: "tr_field:resolution", Type: "change",
		Payload: json.RawMessage(`{"value":"Done"}`),
	})
	_, _ = sess.Event(context.Background(), godeplugin.EventRequest{
		SessionID: "sib-tr-1", ViewID: "main", OpID: "op-conf-85", NodeID: "tr_confirm", Type: "activate",
	})
	_ = readValid()

	mu.Lock()
	gotKeys := slices.Clone(postedKeys)
	gotRes := postedRes
	mu.Unlock()
	if !slices.Equal(gotKeys, []string{"YAAS-25084", "YAAS-25085"}) || gotRes != "10000" {
		t.Fatalf("unexpected sibling transitions: keys=%v resolution=%q", gotKeys, gotRes)
	}
}
