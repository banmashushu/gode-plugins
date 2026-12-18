package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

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
			// Put Group DM before 1v1 DM in raw order to verify smart DM sorting puts 1v1 first.
			{ID: "G01", Name: "hongwei.zhang, chuan.zhang, wei.li1", Kind: "mpim"},
			{ID: "D01", Name: "Edward Tan", Kind: "im"},
			{ID: "D02", Name: "Mumu Lin", Kind: "im"},
		},
		messages: map[string][]Message{
			"C01": {
				{
					TS:        "1700000050.000000",
					ChannelID: "C01",
					Author:    "Joiner",
					TimeText:  "2026-12-18 14:00",
					Text:      "@Joiner has joined the channel",
				},
				{
					TS:         "1700000100.000001",
					ChannelID:  "C01",
					Author:     "Alice",
					TimeText:   "2026-12-18 14:10",
					Text:       "检查 internal/order/sync.go:142 关联 ENG-428",
					ReplyCount: 2,
				},
			},
			"D01": {
				{TS: "1700000200.000001", ChannelID: "D01", Author: "Edward Tan", TimeText: "14:20", Text: "你好，看下这个接口"},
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

func TestSlackPluginSidebarSortingHidingAndMCP(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	stub := newStubBackend()
	p.SetBackend(stub)

	// DMs tab: 1v1 DMs (D01, D02) should appear before Group DM (G01) by default.
	dmView, err := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: "dms"})
	if err != nil {
		t.Fatalf("QueryView dms failed: %v", err)
	}
	if len(dmView.Items) != 4 { // open_workspace + 3 DMs
		t.Fatalf("expected 4 items, got %d", len(dmView.Items))
	}
	if dmView.Items[1].ID != "ch:D01" || dmView.Items[2].ID != "ch:D02" || dmView.Items[3].ID != "ch:G01" {
		t.Fatalf("expected 1v1 DMs before Group DM, got: %s, %s, %s", dmView.Items[1].ID, dmView.Items[2].ID, dmView.Items[3].ID)
	}

	// Manual reorder: move D02 up above D01.
	resMove, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "slack.moveUp", Payload: "D02|im,mpim"})
	if err != nil || resMove.ToastTone != "ok" {
		t.Fatalf("moveUp failed: res=%+v err=%v", resMove, err)
	}
	dmView2, _ := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: "dms"})
	if dmView2.Items[1].ID != "ch:D02" {
		t.Fatalf("expected D02 moved to top, got %s", dmView2.Items[1].ID)
	}

	// Hide G01 Group DM and confirm it moves to hidden filter.
	if _, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "slack.hideChannel", Payload: "G01"}); err != nil {
		t.Fatalf("hideChannel failed: %v", err)
	}
	dmView3, _ := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: "dms"})
	if len(dmView3.Items) != 3 { // open_workspace + D02 + D01
		t.Fatalf("expected G01 hidden, got %d items", len(dmView3.Items))
	}
	hiddenView, _ := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: "dms", FilterID: "hidden"})
	if len(hiddenView.Items) != 1 || hiddenView.Items[0].ID != "ch:G01" {
		t.Fatalf("expected G01 in hidden view, got %+v", hiddenView.Items)
	}

	// Channel virtual document should filter out join noise by default.
	doc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "slack://channel/C01"})
	if err != nil {
		t.Fatalf("OpenDocument channel failed: %v", err)
	}
	if strings.Contains(doc.MarkdownBody, "has joined the channel") {
		t.Fatalf("expected join noise filtered out of document: %s", doc.MarkdownBody)
	}
	if !strings.Contains(doc.MarkdownBody, "ENG-428") || len(doc.LinkedItems) != 1 {
		t.Fatalf("unexpected channel document: %+v", doc)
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

func TestSlackNativeWorkbenchWidgetsAndFallback(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	stub := newStubBackend()
	p.SetBackend(stub)

	// 1. Native rich widgets (ui.widgets/1) renderer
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

	// Validate loading progress bar renders validly when loading=true.
	ws := wdSession.(*slackWorkspaceSession)
	ws.mu.Lock()
	ws.loading = true
	ws.loadingLabel = "正在拉取 #eng-platform 的消息…"
	ws.mu.Unlock()
	loadingView, err := wdSession.View(ctx, godeplugin.ViewRequest{SessionID: "s-wd", ViewID: "v1"})
	if err != nil {
		t.Fatalf("loading View failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(loadingView, "native", widgetCaps); err != nil {
		t.Fatalf("ui.widgets/1 validation with progress bar failed: %v", err)
	}
	ws.mu.Lock()
	ws.loading = false
	ws.mu.Unlock()

	// Switch to DMs tab, select D01, send message, hide channel.
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w1", Type: "select", NodeID: "sb_tabs",
		Payload: json.RawMessage(`{"id":"dms"}`),
	}); err != nil {
		t.Fatalf("switch to dms tab failed: %v", err)
	}
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w2", Type: "list.select", NodeID: "channel_list",
		Payload: json.RawMessage(`{"id":"ch_D01"}`),
	}); err != nil {
		t.Fatalf("select D01 failed: %v", err)
	}
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w3", Type: "change", NodeID: "composer_input",
		Payload: json.RawMessage(`{"value":"收到，马上看"}`),
	}); err != nil {
		t.Fatalf("composer_input failed: %v", err)
	}
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w4", Type: "activate", NodeID: "composer_send",
	}); err != nil {
		t.Fatalf("composer_send failed: %v", err)
	}
	if len(stub.sent) != 1 || stub.sent[0].ChannelID != "D01" {
		t.Fatalf("expected message sent to D01, got %+v", stub.sent)
	}
	if _, err := wdSession.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-wd", ViewID: "v1", OpID: "w5", Type: "activate", NodeID: "hide_channel",
	}); err != nil {
		t.Fatalf("hide_channel failed: %v", err)
	}
	afterHideView, err := wdSession.View(ctx, godeplugin.ViewRequest{SessionID: "s-wd", ViewID: "v1"})
	if err != nil {
		t.Fatalf("view after hide failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(afterHideView, "native", widgetCaps); err != nil {
		t.Fatalf("validation after hide failed: %v", err)
	}

	// 2. Classic native (ui.native/1 only) fallback renderer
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

func TestManifestPureNativeAndNoDuplicateRenderers(t *testing.T) {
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
	if slices.Contains(mf.Permissions, "ui:webview") {
		t.Fatalf("expected pure native manifest without ui:webview permission")
	}
	for _, panel := range mf.Contributes.Panels {
		seen := map[string]bool{}
		for _, r := range panel.Renderers {
			if r.Kind != "native" {
				t.Fatalf("expected pure native renderer, got %q", r.Kind)
			}
			if !slices.Contains(r.Requires, godeplugin.CapabilityWidgets) {
				t.Fatalf("expected panel %q native renderer to require %q", panel.ID, godeplugin.CapabilityWidgets)
			}
			if seen[r.Kind] {
				t.Fatalf("panel %q has duplicate renderer kind %q", panel.ID, r.Kind)
			}
			seen[r.Kind] = true
		}
	}
}

func TestServerSurfaceOpenAndFirstViewVersionIsOne(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	p := NewSlackPlugin()
	srv := godeplugin.NewServer(outW, p)
	if err := srv.RegisterSurface(slackWorkspacePanel, p, godeplugin.SurfaceOptions{
		Panel: true, Native: true, Widgets: true,
	}); err != nil {
		t.Fatalf("RegisterSurface failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, inR)
		_ = outW.Close()
	}()

	br := bufio.NewReader(outR)
	call := func(id int, method string, params any) godeplugin.RPCMessage {
		t.Helper()
		rawParams, _ := json.Marshal(params)
		idRaw, _ := json.Marshal(id)
		if err := godeplugin.WriteMessage(inW, godeplugin.RPCMessage{
			JSONRPC: "2.0", ID: idRaw, Method: method, Params: rawParams,
		}); err != nil {
			t.Fatalf("write %s: %v", method, err)
		}
		for {
			msgBytes, err := godeplugin.ReadMessage(br)
			if err != nil {
				t.Fatalf("read %s: %v", method, err)
			}
			var msg godeplugin.RPCMessage
			if err := json.Unmarshal(msgBytes, &msg); err != nil {
				t.Fatalf("decode %s: %v", method, err)
			}
			// Skip async server notifications (e.g. surface/invalidate).
			if len(msg.ID) == 0 {
				continue
			}
			if msg.Error != nil {
				t.Fatalf("%s returned RPC error (%d): %s", method, msg.Error.Code, msg.Error.Message)
			}
			return msg
		}
	}

	// 1. Initialize with events/1 + ui.widgets/1 enabled (triggers async path in Open).
	call(1, godeplugin.MethodInitialize, godeplugin.InitParams{
		ProtocolVersion: 1,
		HostCapabilities: []string{
			godeplugin.CapabilitySurface,
			godeplugin.CapabilityPanel,
			godeplugin.CapabilityNative,
			godeplugin.CapabilityWidgets,
			godeplugin.CapabilityProviders,
			godeplugin.CapabilityEvents,
		},
	})
	p.SetBackend(newStubBackend())

	// 2. Open panel (launches async initial load which must NOT bump first ViewVersion above 1).
	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	call(2, godeplugin.MethodSurfaceOpen, godeplugin.OpenRequest{
		SessionID:          "sess-1",
		ProviderID:         slackWorkspacePanel,
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &caps,
	})

	// 3. First surface/view must succeed with ViewVersion == 1.
	viewMsg := call(3, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
		SessionID: "sess-1",
		ViewID:    "view-1",
		Revision:  0,
	})
	var vr godeplugin.ViewResult
	if err := json.Unmarshal(viewMsg.Result, &vr); err != nil || vr.ViewVersion != 1 {
		t.Fatalf("expected ViewVersion=1 on first view, got %+v err=%v", vr, err)
	}

	// 4. Subsequent event + view must advance cleanly.
	call(4, godeplugin.MethodSurfaceEvent, godeplugin.EventRequest{
		SessionID:    "sess-1",
		ViewID:       "view-1",
		OpID:         "op-1",
		BaseRevision: 0,
		ViewVersion:  vr.ViewVersion,
		Type:         "select",
		NodeID:       "sb_tabs",
		Payload:      json.RawMessage(`{"id":"dms"}`),
	})
	viewMsg2 := call(5, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
		SessionID: "sess-1",
		ViewID:    "view-1",
		Revision:  0,
	})
	var vr2 godeplugin.ViewResult
	if err := json.Unmarshal(viewMsg2.Result, &vr2); err != nil || vr2.ViewVersion < 2 {
		t.Fatalf("expected ViewVersion>=2 after event, got %+v err=%v", vr2, err)
	}

	call(6, godeplugin.MethodShutdown, map[string]any{})
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("server exited with error: %v", err)
	}
}

func TestServerSurfaceFullLifecycleAllControls(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	p := NewSlackPlugin()
	srv := godeplugin.NewServer(outW, p)
	if err := srv.RegisterSurface(slackWorkspacePanel, p, godeplugin.SurfaceOptions{
		Panel: true, Native: true, Widgets: true,
	}); err != nil {
		t.Fatalf("RegisterSurface failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, inR)
		_ = outW.Close()
	}()

	br := bufio.NewReader(outR)
	invalidations := 0
	call := func(id int, method string, params any) godeplugin.RPCMessage {
		t.Helper()
		rawParams, _ := json.Marshal(params)
		idRaw, _ := json.Marshal(id)
		if err := godeplugin.WriteMessage(inW, godeplugin.RPCMessage{
			JSONRPC: "2.0", ID: idRaw, Method: method, Params: rawParams,
		}); err != nil {
			t.Fatalf("write %s: %v", method, err)
		}
		for {
			msgBytes, err := godeplugin.ReadMessage(br)
			if err != nil {
				t.Fatalf("read %s: %v", method, err)
			}
			var msg godeplugin.RPCMessage
			if err := json.Unmarshal(msgBytes, &msg); err != nil {
				t.Fatalf("decode %s: %v", method, err)
			}
			if len(msg.ID) == 0 {
				if msg.Method == godeplugin.MethodSurfaceInvalidate {
					invalidations++
				}
				continue
			}
			if msg.Error != nil {
				t.Fatalf("%s returned RPC error (%d): %s", method, msg.Error.Code, msg.Error.Message)
			}
			return msg
		}
	}

	// Initialize without events/1 so operations run deterministically synchronously
	// while exercising EVERY control through Server's strict validation gate.
	call(1, godeplugin.MethodInitialize, godeplugin.InitParams{
		ProtocolVersion: 1,
		HostCapabilities: []string{
			godeplugin.CapabilitySurface,
			godeplugin.CapabilityPanel,
			godeplugin.CapabilityNative,
			godeplugin.CapabilityWidgets,
			godeplugin.CapabilityProviders,
		},
	})
	stub := newStubBackend()
	p.SetBackend(stub)

	caps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	call(2, godeplugin.MethodSurfaceOpen, godeplugin.OpenRequest{
		SessionID: "sess-full", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "native",
		RenderCapabilities: &caps,
	})

	view := func(reqID int) godeplugin.ViewResult {
		t.Helper()
		m := call(reqID, godeplugin.MethodSurfaceView, godeplugin.ViewRequest{
			SessionID: "sess-full", ViewID: "main", Revision: 0,
		})
		var vr godeplugin.ViewResult
		if err := json.Unmarshal(m.Result, &vr); err != nil {
			t.Fatalf("decode view: %v", err)
		}
		return vr
	}

	ev := func(reqID int, opID string, viewVer uint64, typ, nodeID string, payload string) godeplugin.EventResult {
		t.Helper()
		req := godeplugin.EventRequest{
			SessionID: "sess-full", ViewID: "main", OpID: opID,
			BaseRevision: 0, ViewVersion: viewVer, Type: typ, NodeID: nodeID,
		}
		if payload != "" {
			req.Payload = json.RawMessage(payload)
		}
		m := call(reqID, godeplugin.MethodSurfaceEvent, req)
		var er godeplugin.EventResult
		if err := json.Unmarshal(m.Result, &er); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		return er
	}

	v := view(3)
	if v.ViewVersion != 1 {
		t.Fatalf("expected ViewVersion=1, got %d", v.ViewVersion)
	}

	// 1. Composer input returns Refresh: "none" (no redundant View needed before send!)
	er := ev(4, "op-draft", v.ViewVersion, "change", "composer_input", `{"value":"hello from rpc test"}`)
	if er.Refresh != "none" || er.ViewVersion != v.ViewVersion {
		t.Fatalf("expected Refresh=none and unchanged ViewVersion for composer_input, got %+v", er)
	}
	// Immediately send using same ViewVersion (verifies Server kept v.Root valid!)
	er = ev(5, "op-send", v.ViewVersion, "activate", "composer_send", "")
	if er.Refresh != "view" {
		t.Fatalf("expected Refresh=view for composer_send, got %+v", er)
	}
	if len(stub.sent) != 1 || stub.sent[0].Text != "hello from rpc test" {
		t.Fatalf("expected sent message, got %+v", stub.sent)
	}
	v = view(6)

	// 2. Per-message interactive controls: 1-click Reaction, Quote, Clear draft, Thread reply.
	ev(7, "op-react", v.ViewVersion, "activate", "react_thumbsup_1700000100.000001", "")
	if len(stub.reacts) != 1 || stub.reacts[0] != "C01:1700000100.000001:thumbsup" {
		t.Fatalf("expected thumbsup reaction, got %+v", stub.reacts)
	}
	v = view(8)
	ev(9, "op-quote", v.ViewVersion, "activate", "quote_ts_1700000100.000001", "")
	v = view(10)
	if rawV, _ := json.Marshal(v); !strings.Contains(string(rawV), `Alice: 检查`) {
		t.Fatalf("expected quoted message in sticky composer, got %s", string(rawV))
	}
	ev(11, "op-clear-draft", v.ViewVersion, "activate", "clear_draft", "")
	v = view(12)

	ev(13, "op-thr-open", v.ViewVersion, "activate", "thread_ts_1700000100.000001", "")
	v = view(14)
	er = ev(15, "op-thr-input", v.ViewVersion, "change", "thread_input", `{"value":"thread reply text"}`)
	if er.Refresh != "none" {
		t.Fatalf("expected Refresh=none for thread_input, got %+v", er)
	}
	ev(16, "op-thr-send", v.ViewVersion, "activate", "thread_send", "")
	v = view(17)
	if len(stub.sent) != 2 || stub.sent[1].ThreadTS == "" {
		t.Fatalf("expected thread reply sent, got %+v", stub.sent)
	}
	ev(18, "op-thr-close", v.ViewVersion, "activate", "thread_close", "")
	v = view(19)

	// 3. Switch to Search tab, press Enter in search_input -> auto-search -> pick hit.
	ev(20, "op-tab-search", v.ViewVersion, "select", "sb_tabs", `{"id":"search"}`)
	v = view(21)
	er = ev(22, "op-search-enter", v.ViewVersion, "change", "search_input", `{"value":"ENG-428"}`)
	if er.Refresh != "view" {
		t.Fatalf("expected search_input change to trigger Refresh=view search, got %+v", er)
	}
	v = view(23)
	ev(24, "op-hit-select", v.ViewVersion, "list.select", "hit_list", `{"id":"hit_0_C01"}`)
	v = view(25)

	// 4. Pin, hide, jump to hidden filter via left card button, unhide.
	ev(26, "op-pin", v.ViewVersion, "activate", "toggle_pin", "")
	v = view(27)
	ev(28, "op-hide", v.ViewVersion, "activate", "hide_channel", "")
	v = view(29)
	ev(30, "op-show-hidden", v.ViewVersion, "activate", "show_hidden_filter", "")
	v = view(31)
	ev(32, "op-pick-hidden", v.ViewVersion, "list.select", "channel_list", `{"id":"ch_C01"}`)
	v = view(33)
	ev(34, "op-unhide", v.ViewVersion, "activate", "unhide_channel", "")
	_ = view(35)

	call(36, godeplugin.MethodShutdown, map[string]any{})
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("server exited with error: %v", err)
	}
	_ = invalidations
}

func TestSelfMessageDetectionEmojiAndStickySplitLayout(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	// Clear OS hints so we strictly test 1v1 DM self-deduction.
	p.osFullName = ""
	p.osUsername = ""
	stub := newStubBackend()
	stub.channels = append(stub.channels, Channel{ID: "D99", Name: "Yu Fu", Kind: "im"})
	stub.messages["D99"] = []Message{
		{TS: "1700000300.000001", ChannelID: "D99", Author: "Yu Fu", AuthorID: "U_YU", Text: "codex :eyes:"},
		{TS: "1700000310.000002", ChannelID: "D99", Author: "Chuan Zhang", AuthorID: "U_ME", Text: ":thankyou: :joy:"},
	}
	p.SetBackend(stub)

	widgetCaps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(ctx, godeplugin.OpenRequest{
		SessionID: "s-self", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "native",
		RenderCapabilities: &widgetCaps,
	}, nil)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer sess.Close(ctx)

	_, _ = sess.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-self", ViewID: "main", OpID: "t1", Type: "select", NodeID: "sb_tabs",
		Payload: json.RawMessage(`{"id":"dms"}`),
	})
	_, _ = sess.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-self", ViewID: "main", OpID: "t2", Type: "list.select", NodeID: "channel_list",
		Payload: json.RawMessage(`{"id":"ch_D99"}`),
	})
	vr, err := sess.View(ctx, godeplugin.ViewRequest{SessionID: "s-self", ViewID: "main"})
	if err != nil {
		t.Fatalf("View failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(vr, "native", widgetCaps); err != nil {
		t.Fatalf("validation failed: %v", err)
	}
	// Right child must be a vertical split with sticky composer_pane at the bottom.
	if vr.Root.Type != "split" || len(vr.Root.Children) != 2 || vr.Root.Children[1].ID != "right_split" {
		t.Fatalf("expected nested right_split for sticky composer, got %+v", vr.Root)
	}
	raw, _ := json.Marshal(vr)
	s := string(raw)
	if !strings.Contains(s, `"text":"我"`) || !strings.Contains(s, `"text":"对方"`) {
		t.Fatalf("expected distinct 我 and 对方 badges in DM cards, got: %s", s)
	}
	if !strings.Contains(s, "👀") || !strings.Contains(s, "🙏") || !strings.Contains(s, "😂") {
		t.Fatalf("expected Slack emoji shortcodes rendered as Unicode emojis, got: %s", s)
	}
	// Verify learned self identity persists for public channels too.
	if !p.isSelfMessage(Message{Author: "Chuan Zhang", AuthorID: "U_ME"}, &Channel{ID: "C01", Kind: "public"}) {
		t.Fatalf("expected learned self identity to recognize Chuan Zhang in public channels")
	}
}

func TestNativeWidgetsBudgetNewestMessagesAndDedupe(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	stub := newStubBackend()
	// Duplicate channel ID + 80 messages including huge pipe-heavy log + invalid UTF-8 + empty body.
	stub.channels = append(stub.channels, Channel{ID: "C01", Name: "eng-platform-dup", Kind: "public"})
	bigMsgs := make([]Message, 0, 80)
	for i := 0; i < 80; i++ {
		text := strings.Repeat("a|b|c|d|e|f|g|h|i|j|k|l|m|n|o|p|q|r|s|t|u|v|w|x|y|z\n", 5)
		if i == 78 {
			text = "" // attachment-only message
		}
		if i == 79 {
			text = "LATEST_MESSAGE_MARKER_79_" + string([]byte{0xff, 0xfe})
		}
		bigMsgs = append(bigMsgs, Message{
			TS:        "170000" + strings.Repeat("0", 4-len(string(rune('0'+i/10)))) + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ".000001",
			ChannelID: "C01",
			Author:    "User",
			TimeText:  "2026-12-18 15:00",
			Text:      text,
		})
	}
	// Assign clean strictly increasing TS values.
	for i := range bigMsgs {
		bigMsgs[i].TS = "1700000" + string(rune('1'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10)) + ".000001"
	}
	stub.messages["C01"] = bigMsgs
	p.SetBackend(stub)

	widgetCaps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(ctx, godeplugin.OpenRequest{
		SessionID: "s-budget", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "native",
		RenderCapabilities: &widgetCaps,
	}, nil)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer sess.Close(ctx)

	vr, err := sess.View(ctx, godeplugin.ViewRequest{SessionID: "s-budget", ViewID: "main"})
	if err != nil {
		t.Fatalf("View failed: %v", err)
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(vr, "native", widgetCaps); err != nil {
		t.Fatalf("budget view failed validation: %v", err)
	}

	rawJSON, _ := json.Marshal(vr)
	if !strings.Contains(string(rawJSON), "LATEST_MESSAGE_MARKER_79_") {
		t.Fatalf("expected newest message #79 to be preserved in feed_md, not truncated off the end")
	}
	if !strings.Contains(string(rawJSON), "[附件或富文本消息]") {
		t.Fatalf("expected empty attachment-only message placeholder in feed_md")
	}
}

type slowCountingBackend struct {
	*stubSlackBackend
	listCalls int
	sendErr   error
}

func (b *slowCountingBackend) ListChannels(ctx context.Context, types, cursor string, limit int) (ChannelPage, error) {
	b.listCalls++
	time.Sleep(40 * time.Millisecond)
	return b.stubSlackBackend.ListChannels(ctx, types, cursor, limit)
}

func (b *slowCountingBackend) SendMessage(ctx context.Context, chID, threadTS, text string) (Message, error) {
	if b.sendErr != nil {
		return Message{}, b.sendErr
	}
	return b.stubSlackBackend.SendMessage(ctx, chID, threadTS, text)
}

func TestSingleflightAndDraftRestoreOnSendError(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	sb := &slowCountingBackend{stubSlackBackend: newStubBackend()}
	p.SetBackend(sb)

	// 5 concurrent callers requesting the same channel list must collapse to 1 backend call.
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		go func() {
			_, err := p.cachedRawListChannels(ctx, "im,mpim", "", 30, false)
			errs <- err
		}()
	}
	for i := 0; i < 5; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("singleflight call failed: %v", err)
		}
	}
	if sb.listCalls != 1 {
		t.Fatalf("expected singleflight to collapse 5 concurrent calls to 1, got %d", sb.listCalls)
	}

	// SendMessage failure must restore draftText so user never loses typed message.
	sb.sendErr = io.ErrUnexpectedEOF
	widgetCaps := godeplugin.CapabilityList{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	sess, _, err := p.Open(ctx, godeplugin.OpenRequest{
		SessionID: "s-err", ProviderID: slackWorkspacePanel, Mode: "panel", Renderer: "native",
		RenderCapabilities: &widgetCaps,
	}, nil)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer sess.Close(ctx)
	_, _ = sess.View(ctx, godeplugin.ViewRequest{SessionID: "s-err", ViewID: "main"})
	_, _ = sess.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-err", ViewID: "main", OpID: "d1", Type: "change", NodeID: "composer_input",
		Payload: json.RawMessage(`{"value":"important unsent message"}`),
	})
	_, _ = sess.Event(ctx, godeplugin.EventRequest{
		SessionID: "s-err", ViewID: "main", OpID: "d2", Type: "activate", NodeID: "composer_send",
	})
	ws := sess.(*slackWorkspaceSession)
	ws.mu.Lock()
	gotDraft := ws.draftText
	ws.mu.Unlock()
	if gotDraft != "important unsent message" {
		t.Fatalf("expected draftText restored on send failure, got %q", gotDraft)
	}
}

func TestSidebarNoDuplicateLeftRightStarIcons(t *testing.T) {
	ctx := context.Background()
	p := NewSlackPlugin()
	p.SetBackend(newStubBackend())

	for _, tab := range []string{"channels", "dms"} {
		res, err := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: slackSidebarViewID, Tab: tab})
		if err != nil {
			t.Fatalf("QueryView(%s) failed: %v", tab, err)
		}
		for _, it := range res.Items {
			if it.QuickAction != nil && it.Icon == it.QuickAction.Icon {
				t.Fatalf("tab=%s item=%s has identical left/right icon %q", tab, it.ID, it.Icon)
			}
			if strings.Contains(it.Subtitle, "▶") {
				t.Fatalf("tab=%s item=%s has misleading play-triangle subtitle %q", tab, it.ID, it.Subtitle)
			}
		}
	}
}
