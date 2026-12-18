package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type stubSlackBackend struct {
	channels []Channel
	messages map[string][]Message
	threads  map[string][]Message
	sent     []Message
	reacts   []string
}

func newStubBackend() *stubSlackBackend {
	return &stubSlackBackend{
		channels: []Channel{
			{ID: "C01", Name: "eng-platform", Kind: "public", Topic: "Core platform"},
			{ID: "C02", Name: "arch-review", Kind: "private", Topic: "Architecture"},
			{ID: "D01", Name: "lin.chen", Kind: "im"},
		},
		messages: map[string][]Message{
			"C01": {
				{
					TS:         "1700000100.000001",
					ChannelID:  "C01",
					Author:     "Alice",
					TimeText:   "2026-12-18 14:10",
					Text:       "检查 internal/order/sync.go:142 关联 ENG-428",
					ReplyCount: 2,
				},
			},
		},
		threads: map[string][]Message{
			"C01:1700000100.000001": {
				{TS: "1700000100.000001", ThreadTS: "1700000100.000001", Author: "Alice", TimeText: "14:10", Text: "检查 internal/order/sync.go:142 关联 ENG-428"},
				{TS: "1700000120.000002", ThreadTS: "1700000100.000001", Author: "Bob", TimeText: "14:12", Text: "确认是锁重入导致的超时"},
			},
		},
	}
}

func (s *stubSlackBackend) Mode() string        { return BackendModeClaudeRelay }
func (s *stubSlackBackend) Configured() bool    { return true }
func (s *stubSlackBackend) StatusLabel() string { return "Claude 中转 (haiku)" }
func (s *stubSlackBackend) Stats() RelayStats   { return RelayStats{Requests: 1} }
func (s *stubSlackBackend) Close() error        { return nil }

func (s *stubSlackBackend) TestConnection(context.Context) (AccountInfo, error) {
	return AccountInfo{Workspace: "Acme", User: "Alice", Mode: s.Mode(), Detail: "OK"}, nil
}

func (s *stubSlackBackend) ListChannels(_ context.Context, types, _ string, _ int) (ChannelPage, error) {
	var out []Channel
	for _, ch := range s.channels {
		if strings.Contains(types, "im") {
			if ch.Kind == "im" || ch.Kind == "mpim" {
				out = append(out, ch)
			}
		} else {
			if ch.Kind == "public" || ch.Kind == "private" {
				out = append(out, ch)
			}
		}
	}
	return ChannelPage{Channels: out}, nil
}

func (s *stubSlackBackend) ReadChannel(_ context.Context, chID, _ string, _ int) (MessagePage, error) {
	return MessagePage{ChannelID: chID, ChannelName: "eng-platform", Messages: slices.Clone(s.messages[chID])}, nil
}

func (s *stubSlackBackend) ReadThread(_ context.Context, chID, ts, _ string, _ int) (MessagePage, error) {
	return MessagePage{ChannelID: chID, ChannelName: "eng-platform", Messages: slices.Clone(s.threads[chID+":"+ts])}, nil
}

func (s *stubSlackBackend) SearchMessages(_ context.Context, query string, _ int) (SearchPage, error) {
	return SearchPage{
		Query: query,
		Hits: []SearchHit{
			{ChannelID: "C01", ChannelName: "eng-platform", TS: "1700000100.000001", ThreadTS: "1700000100.000001", Author: "Alice", Text: "匹配 " + query, ReplyCount: 2},
		},
	}, nil
}

func (s *stubSlackBackend) SendMessage(_ context.Context, chID, threadTS, text string) (Message, error) {
	m := Message{TS: "1700000999.000001", ChannelID: chID, ThreadTS: threadTS, Author: "我", TimeText: "刚刚", Text: text}
	s.sent = append(s.sent, m)
	return m, nil
}

func (s *stubSlackBackend) AddReaction(_ context.Context, chID, ts, emoji string) error {
	s.reacts = append(s.reacts, chID+":"+ts+":"+emoji)
	return nil
}

func TestSlackPluginSidebarDocumentsActionsAndMCP(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	stub := newStubBackend()
	p.SetBackend(stub)

	// Sidebar channels tab
	view, err := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: "channels"})
	if err != nil {
		t.Fatalf("QueryView failed: %v", err)
	}
	if len(view.Items) != 3 { // open_workspace + 2 channels
		t.Fatalf("expected 3 items, got %d", len(view.Items))
	}

	// Sidebar search tab
	searchView, err := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: "search", Query: "ENG-428"})
	if err != nil || len(searchView.Items) != 1 {
		t.Fatalf("search QueryView failed: items=%d err=%v", len(searchView.Items), err)
	}

	// Channel virtual document
	doc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "slack://channel/C01"})
	if err != nil {
		t.Fatalf("OpenDocument channel failed: %v", err)
	}
	if !strings.Contains(doc.MarkdownBody, "ENG-428") || len(doc.LinkedItems) != 1 {
		t.Fatalf("unexpected channel document: %+v", doc)
	}

	// Slack permalink document interception
	tdoc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "https://acme.slack.com/archives/C01/p1700000100000001?thread_ts=1700000100.000001"})
	if err != nil || !strings.Contains(tdoc.MarkdownBody, "锁重入") {
		t.Fatalf("OpenDocument permalink failed: doc=%+v err=%v", tdoc, err)
	}

	// AI handoff action
	act, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "slack.sendToAI", Payload: "C01|1700000100.000001"})
	if err != nil || act.InvokeAI == nil || len(act.InvokeAI.Attachments) != 1 {
		t.Fatalf("sendToAI failed: act=%+v err=%v", act, err)
	}
	if !strings.Contains(act.InvokeAI.Prompt, "ENG-428") || !strings.Contains(act.InvokeAI.Prompt, "internal/order/sync.go:142") {
		t.Fatalf("expected detected Jira/code refs in AI prompt, got: %s", act.InvokeAI.Prompt)
	}

	// MCP tools
	tools, err := p.ListMCPTools(ctx)
	if err != nil || len(tools) != 6 {
		t.Fatalf("expected 6 MCP tools, got %d err=%v", len(tools), err)
	}
	res, err := p.CallMCPTool(ctx, godeplugin.MCPToolCallParams{
		Name:      "slack_post_message",
		Arguments: json.RawMessage(`{"channel_id":"C01","text":"hi from mcp"}`),
	})
	if err != nil || res.IsError || len(stub.sent) != 1 {
		t.Fatalf("MCP slack_post_message failed: res=%+v err=%v sent=%d", res, err, len(stub.sent))
	}
}

func TestSlackWorkspacePanelAllThreeRenderTiers(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	stub := newStubBackend()
	p.SetBackend(stub)

	// 1. WebView renderer
	wvSession, _, err := p.Open(ctx, godeplugin.OpenRequest{
		SessionID: "s-wv", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "webview",
	}, nil)
	if err != nil {
		t.Fatalf("Open webview failed: %v", err)
	}
	defer wvSession.Close(ctx)

	wvView, err := wvSession.View(ctx, godeplugin.ViewRequest{SessionID: "s-wv", ViewID: "v1"})
	if err != nil {
		t.Fatalf("webview View failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceView(wvView, "webview"); err != nil {
		t.Fatalf("webview validation failed: %v", err)
	}

	// Open thread & send reply via webview message
	if _, err := wvSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wv", ViewID: "v1", OpID: "op1", Type: "message", NodeID: "page",
		Payload: json.RawMessage(`{"op":"openThread","channelId":"C01","threadTs":"1700000100.000001"}`),
	}); err != nil {
		t.Fatalf("webview openThread failed: %v", err)
	}
	if _, err := wvSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wv", ViewID: "v1", OpID: "op2", Type: "message", NodeID: "page",
		Payload: json.RawMessage(`{"op":"sendMessage","channelId":"C01","threadTs":"1700000100.000001","text":"收到，马上修复"}`),
	}); err != nil {
		t.Fatalf("webview sendMessage failed: %v", err)
	}
	if len(stub.sent) != 1 || stub.sent[0].ThreadTS != "1700000100.000001" {
		t.Fatalf("expected thread reply sent, got %+v", stub.sent)
	}

	// 2. Native rich widgets (ui.widgets/1) renderer
	widgetCaps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	wdSession, _, err := p.Open(ctx, godeplugin.OpenRequest{
		SessionID: "s-wd", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "native",
		RenderCapabilities: &widgetCaps,
	}, nil)
	if err != nil {
		t.Fatalf("Open native widgets failed: %v", err)
	}
	defer wdSession.Close(ctx)

	wdView, err := wdSession.View(ctx, godeplugin.ViewRequest{SessionID: "s-wd", ViewID: "v1"})
	if err != nil {
		t.Fatalf("native widgets View failed: %v", err)
	}
	if wdView.Root.Type != "split" {
		t.Fatalf("expected split root for ui.widgets/1, got %q", wdView.Root.Type)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(wdView, "native", widgetCaps); err != nil {
		t.Fatalf("ui.widgets/1 validation failed: %v", err)
	}

	// Select channel via list.select event and open thread via button
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w1", Type: "list.select", NodeID: "channel_list",
		Payload: json.RawMessage(`{"id":"ch_C01"}`),
	}); err != nil {
		t.Fatalf("list.select failed: %v", err)
	}
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w2", Type: "activate", NodeID: "thread_0",
	}); err != nil {
		t.Fatalf("open thread button failed: %v", err)
	}
	wdView2, err := wdSession.View(ctx, godeplugin.ViewRequest{SessionID: "s-wd", ViewID: "v1"})
	if err != nil {
		t.Fatalf("native widgets View after thread failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(wdView2, "native", widgetCaps); err != nil {
		t.Fatalf("ui.widgets/1 validation with open thread failed: %v", err)
	}

	// 3. Classic native (ui.native/1 only) fallback renderer
	classicCaps := godeplugin.CapabilityList{godeplugin.CapabilityNative}
	clSession, _, err := p.Open(ctx, godeplugin.OpenRequest{
		SessionID: "s-cl", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "native",
		RenderCapabilities: &classicCaps,
	}, nil)
	if err != nil {
		t.Fatalf("Open classic native failed: %v", err)
	}
	defer clSession.Close(ctx)

	clView, err := clSession.View(ctx, godeplugin.ViewRequest{SessionID: "s-cl", ViewID: "v1"})
	if err != nil {
		t.Fatalf("classic native View failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(clView, "native", classicCaps); err != nil {
		t.Fatalf("classic native validation failed: %v", err)
	}
}

func TestManifestNoDuplicateRenderers(t *testing.T) {
	raw, err := os.ReadFile("gode-plugin.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var mf godeplugin.Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if mf.Version != pluginVersion {
		t.Fatalf("manifest version %q != pluginVersion %q", mf.Version, pluginVersion)
	}
	for _, panel := range mf.Contributes.Panels {
		seen := map[string]bool{}
		for _, r := range panel.Renderers {
			if seen[r.Kind] {
				t.Fatalf("panel %q has duplicate renderer kind %q", panel.ID, r.Kind)
			}
			seen[r.Kind] = true
		}
	}
}
