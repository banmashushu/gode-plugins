package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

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
