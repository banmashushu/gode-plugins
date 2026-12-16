package godeplugin

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

const sdkText = "first=第一行\r\nsecond=2\r\n"

func sdkHash(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func sdkOpen(mode, text string) OpenRequest {
	return OpenRequest{SessionID: "s", ProviderID: "form", Renderer: "native", Mode: mode,
		Source: &Source{DocumentID: "d", Name: "form.ini", Kind: "text", Size: int64(len(text)), SHA256: sdkHash(text)}}
}

type sdkProvider struct {
	source Snapshot
	model  *sdkModel
	opens  int
}

func (p *sdkProvider) Open(_ context.Context, req OpenRequest, src Snapshot) (Session, State, error) {
	p.opens++
	p.source = src
	data, err := io.ReadAll(io.NewSectionReader(src, 0, src.Size()))
	if err != nil || int64(len(data)) != req.Source.Size || sdkHash(string(data)) != src.SHA256() || src.SHA256() != req.Source.SHA256 {
		return nil, State{}, fmt.Errorf("invalid snapshot: %w", err)
	}
	p.model = &sdkModel{text: string(data)}
	return p.model, State{StateID: "start"}, nil
}

type sdkModel struct {
	text                           string
	events, serializations, closes int
	onEvent                        func(context.Context, EventRequest) (EventResult, error)
	onSave                         func(context.Context, io.Writer) error
	invalidView                    bool
	detached                       string
}

func (m *sdkModel) View(_ context.Context, req ViewRequest) (ViewResult, error) {
	root := &Node{ID: "form", Type: "column", Children: []Node{
		{ID: "text", Type: "input", Props: NodeProps{Label: "Text", Value: m.text}, Events: []string{"change"}},
		{ID: "tabs", Type: "tabs", Props: NodeProps{Items: []Option{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}}, Selected: "a"}, Events: []string{"select"}},
	}}
	if m.invalidView {
		root.Children[1].ID = "text"
	}
	return ViewResult{Revision: req.Revision, ViewVersion: 1, Root: root}, nil
}

func (m *sdkModel) Event(ctx context.Context, req EventRequest) (EventResult, error) {
	m.events++
	if m.onEvent != nil {
		return m.onEvent(ctx, req)
	}
	if req.Type == "select" {
		return EventResult{State: State{StateID: "start"}, ViewVersion: 2, Refresh: "view"}, nil
	}
	if req.Type == "undo" {
		m.text = sdkText
		return EventResult{State: State{StateID: "start", Revision: req.BaseRevision + 1, CanRedo: true}, Refresh: "view"}, nil
	}
	var payload struct{ Value string }
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return EventResult{}, err
	}
	m.text = payload.Value
	return EventResult{State: State{StateID: fmt.Sprintf("edit-%d", m.events), Revision: req.BaseRevision + 1, CanUndo: true}, Refresh: "view"}, nil
}

func (m *sdkModel) Serialize(ctx context.Context, _ uint64, w io.Writer) error {
	m.serializations++
	if m.onSave != nil {
		return m.onSave(ctx, w)
	}
	_, err := io.WriteString(w, m.text)
	return err
}

func (m *sdkModel) Close(context.Context) error { m.closes++; return nil }

func (m *sdkModel) Detach(_ context.Context, req DetachRequest) error {
	m.detached = req.ViewID
	return nil
}

func sdkDispatch(s *Server, method string, req any) (any, *RPCError) {
	params, err := json.Marshal(req)
	if err != nil {
		panic(err)
	}
	return s.dispatch(context.Background(), method, params)
}

func sdkCall[T any](t *testing.T, s *Server, method string, req any) T {
	t.Helper()
	got, e := sdkDispatch(s, method, req)
	if e != nil {
		t.Fatalf("%s: %v", method, e)
	}
	v, ok := got.(T)
	if !ok {
		t.Fatalf("%s: unexpected %T", method, got)
	}
	return v
}

func sdkFail(t *testing.T, s *Server, method string, req any, code int) {
	t.Helper()
	got, e := sdkDispatch(s, method, req)
	if e == nil || e.Code != code {
		t.Fatalf("%s: got %v, %v, want error %d", method, got, e, code)
	}
}

func sdkInit() InitParams {
	return InitParams{ProtocolVersion: ProtocolVersion, HostCapabilities: []string{CapabilitySurface, CapabilityNative, CapabilityEditor, CapabilityGrid}}
}

func sdkServer(t *testing.T) (*Server, *sdkProvider) {
	t.Helper()
	s := NewServer(io.Discard, BaseHandler{})
	p := &sdkProvider{}
	if err := s.RegisterEditor("form", p); err != nil {
		t.Fatal(err)
	}
	init := sdkCall[InitResult](t, s, MethodInitialize, sdkInit())
	if !slices.Equal(init.Capabilities, []string{CapabilityEditor, CapabilitySurface, CapabilityNative}) {
		t.Fatalf("capabilities %v", init.Capabilities)
	}
	t.Cleanup(func() { sdkDispatch(s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "discard"}) })
	return s, p
}

func sdkReady(t *testing.T, mode string) (*Server, *sdkProvider) {
	t.Helper()
	s, p := sdkServer(t)
	if got := sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen(mode, sdkText)); got.Status != "loading" || p.opens != 0 {
		t.Fatalf("premature open: %+v", got)
	}
	got := sdkCall[LoadResult](t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText), Last: true})
	if got.Status != "ready" || got.StateID != "start" || got.NextOffset != int64(len(sdkText)) || p.opens != 1 {
		t.Fatalf("load: %+v", got)
	}
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "left"})
	return s, p
}

func sdkChange(op string) EventRequest {
	return EventRequest{SessionID: "s", ViewID: "left", ViewVersion: 1, OpID: op, Type: "change", NodeID: "text", Payload: json.RawMessage(`{"value":"changed"}`)}
}

func TestSDKEditorOptIn(t *testing.T) {
	for _, tc := range []struct {
		name       string
		registered bool
		host       InitParams
	}{
		{"legacy handler", false, sdkInit()},
		{"legacy host", true, InitParams{ProtocolVersion: 1}},
		{"missing renderer", true, InitParams{ProtocolVersion: 1, HostCapabilities: []string{CapabilitySurface, CapabilityEditor}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer(io.Discard, BaseHandler{})
			if tc.registered {
				if s.RegisterEditor("bad id", &sdkProvider{}) == nil || s.RegisterEditor("nil", nil) == nil {
					t.Fatal("invalid registration accepted")
				}
				if err := s.RegisterEditor("form", &sdkProvider{}); err != nil {
					t.Fatal(err)
				}
				if s.RegisterEditor("form", &sdkProvider{}) == nil {
					t.Fatal("duplicate registration accepted")
				}
			}
			got := sdkCall[InitResult](t, s, MethodInitialize, tc.host)
			if got.ProtocolVersion != 1 || len(got.Capabilities) > 0 {
				t.Fatalf("legacy handshake changed: %+v", got)
			}
			if _, e := sdkDispatch(s, MethodSurfaceOpen, sdkOpen("edit", sdkText)); e == nil {
				t.Fatal("accepted unnegotiated method")
			}
			if !sdkCall[TestConnectionResult](t, s, MethodTestConn, nil).OK {
				t.Fatal("lost legacy handler")
			}
		})
	}
	s, _ := sdkServer(t)
	if s.RegisterEditor("late", &sdkProvider{}) == nil {
		t.Fatal("late registration accepted")
	}
	for _, change := range []func(*OpenRequest){
		func(r *OpenRequest) { r.Source.Name = "../private.ini" },
		func(r *OpenRequest) { r.Source.Name = "C:\\private.ini" },
		func(r *OpenRequest) { r.Source.SHA256 = "bad" },
		func(r *OpenRequest) { r.Source.Size = -1 },
		func(r *OpenRequest) { r.Source.Size = MaxDocumentBytes + 1 },
		func(r *OpenRequest) { r.Source = nil },
		func(r *OpenRequest) { r.Mode = "panel" },
		func(r *OpenRequest) { r.Renderer = "webview" },
		func(r *OpenRequest) { r.ProviderID = "other" },
	} {
		req := sdkOpen("edit", sdkText)
		change(&req)
		if _, e := sdkDispatch(s, MethodSurfaceOpen, req); e == nil {
			t.Errorf("accepted invalid open: %+v", req)
		}
	}
}

func TestSDKSnapshotVerifiedBeforeOpen(t *testing.T) {
	for _, text := range []string{"", sdkText, strings.Repeat("a", MaxChunkBytes+3)} {
		s, p := sdkServer(t)
		sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen("edit", text))
		cut := min(len(text)/2, MaxChunkBytes)
		if cut > 0 {
			first := LoadRequest{SessionID: "s", Data: []byte(text[:cut])}
			for range 2 {
				got := sdkCall[LoadResult](t, s, MethodSurfaceLoad, first)
				if got.NextOffset != int64(cut) || got.Status != "loading" || p.opens != 0 {
					t.Fatalf("premature snapshot: %+v", got)
				}
			}
		}
		last := LoadRequest{SessionID: "s", Offset: int64(cut), Data: []byte(text[cut:]), Last: true}
		for range 2 {
			got := sdkCall[LoadResult](t, s, MethodSurfaceLoad, last)
			if got.NextOffset != int64(len(text)) || got.Status != "ready" || p.model.text != text || p.opens != 1 {
				t.Fatalf("last acknowledgment: %+v", got)
			}
		}
		sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "clean"})
		if p.model.closes != 1 {
			t.Fatal("model leaked")
		}
		if _, err := p.source.ReadAt(make([]byte, 1), 0); err == nil {
			t.Fatal("snapshot still readable")
		}
	}
	for name, req := range map[string]LoadRequest{
		"offset":    {SessionID: "s", Offset: 1, Data: []byte(sdkText[1:]), Last: true},
		"digest":    {SessionID: "s", Data: []byte(strings.Repeat("x", len(sdkText))), Last: true},
		"length":    {SessionID: "s", Data: []byte("x"), Last: true},
		"oversized": {SessionID: "s", Data: make([]byte, MaxChunkBytes+1)},
	} {
		t.Run(name, func(t *testing.T) {
			s, p := sdkServer(t)
			sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen("edit", sdkText))
			if _, e := sdkDispatch(s, MethodSurfaceLoad, req); e == nil {
				t.Fatal("bad load accepted")
			}
			sdkFail(t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText), Last: true}, CodeExpired)
			if p.opens != 0 {
				t.Fatal("provider received unverified source")
			}
		})
	}
}

func TestSDKOperationAndViewVersions(t *testing.T) {
	s, p := sdkReady(t, "edit")
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "right"})
	req := sdkChange("one")
	edited := sdkCall[EventResult](t, s, MethodSurfaceEvent, req)
	if edited.OpID != "one" || edited.Revision != 1 || edited.StateID == "start" {
		t.Fatalf("unexpected state: %+v", edited)
	}
	if got := sdkCall[EventResult](t, s, MethodSurfaceEvent, req); got != edited || p.model.events != 1 {
		t.Fatal("repeated event mutated model")
	}
	req.Payload = json.RawMessage(`{"value":"different"}`)
	sdkFail(t, s, MethodSurfaceEvent, req, CodeValidation)
	stale := sdkChange("two")
	stale.ViewID = "right"
	sdkFail(t, s, MethodSurfaceEvent, stale, CodeStale)
	// Changing just the envelope must not authorize a revision-0 control.
	stale.BaseRevision, stale.OpID = edited.Revision, "stale-tree"
	sdkFail(t, s, MethodSurfaceEvent, stale, CodeStale)
	for id, want := range map[string]string{"one": "applied", "two": "rejected", "other": "unknown", "": ""} {
		got := sdkCall[StatusResult](t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: id})
		if got.State != edited.State || got.Operation != want {
			t.Fatalf("status %q: %+v", id, got)
		}
	}
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "right", Revision: edited.Revision})
	undo := EventRequest{SessionID: "s", ViewID: "right", BaseRevision: 1, ViewVersion: 1, Type: "undo", OpID: "undo"}
	if got := sdkCall[EventResult](t, s, MethodSurfaceEvent, undo); got.StateID != "start" || got.Revision != 2 {
		t.Fatalf("undo %+v", got)
	}
	sdkFail(t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "right", Revision: 1}, CodeStale)
	p.model.invalidView = true
	sdkFail(t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "third", Revision: 2}, CodeValidation)
	sdkCall[OKResult](t, s, MethodSurfaceDetach, DetachRequest{SessionID: "s", ViewID: "left"})
	if p.model.detached != "left" {
		t.Fatal("per-view model state was not released")
	}
	missing := sdkChange("three")
	missing.BaseRevision = 2
	sdkFail(t, s, MethodSurfaceEvent, missing, CodeExpired)
	if p.model.events != 2 {
		t.Fatal("invalid operation reached model")
	}
}

func TestSDKRefreshInvalidatesCurrentControlsBeforeAnotherEvent(t *testing.T) {
	for _, refresh := range []string{"view", "data", "none"} {
		t.Run(refresh, func(t *testing.T) {
			s, p := sdkReady(t, "edit")
			p.model.onEvent = func(context.Context, EventRequest) (EventResult, error) {
				return EventResult{State: State{StateID: "start"}, Refresh: refresh, ViewVersion: 1}, nil
			}
			req := sdkChange("first")
			first := sdkCall[EventResult](t, s, MethodSurfaceEvent, req)
			if got := sdkCall[EventResult](t, s, MethodSurfaceEvent, req); got != first || p.model.events != 1 {
				t.Fatal("retry after invalidation did not use the recorded result")
			}
			if refresh != "none" {
				sdkFail(t, s, MethodSurfaceEvent, sdkChange("before-refresh"), CodeStale)
				sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "left"})
			}
			sdkCall[EventResult](t, s, MethodSurfaceEvent, sdkChange("second"))
			if p.model.events != 2 {
				t.Fatalf("unexpected provider calls: %d", p.model.events)
			}
		})
	}
}

func TestSDKReadOnly(t *testing.T) {
	s, p := sdkReady(t, "read")
	sdkFail(t, s, MethodSurfaceEvent, sdkChange("edit"), CodeForbidden)
	sdkFail(t, s, MethodSurfacePrepareSave, PrepareSaveRequest{SessionID: "s", Revision: 0, SaveID: "save", Purpose: "save"}, CodeForbidden)
	if p.model.events != 0 || p.model.serializations != 0 {
		t.Fatal("read-only session mutated")
	}
	selectTab := EventRequest{SessionID: "s", ViewID: "left", ViewVersion: 1, Type: "select", NodeID: "tabs", OpID: "tab", Payload: json.RawMessage(`{"id":"b"}`)}
	got := sdkCall[EventResult](t, s, MethodSurfaceEvent, selectTab)
	if got.Revision != 0 || got.ViewVersion != 2 {
		t.Fatalf("view-only operation: %+v", got)
	}
	selectTab.OpID = "again"
	sdkFail(t, s, MethodSurfaceEvent, selectTab, CodeStale)
}

func TestSDKSaveTransaction(t *testing.T) {
	s, p := sdkReady(t, "edit")
	req := PrepareSaveRequest{SessionID: "s", Revision: 0, SaveID: "first", Purpose: "save"}
	prepared := sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, req)
	if prepared.SHA256 != sdkHash(sdkText) || prepared.Size != int64(len(sdkText)) || prepared.StateID != "start" || prepared.SaveID != req.SaveID {
		t.Fatalf("bad output %+v", prepared)
	}
	if got := sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, req); got != prepared || p.model.serializations != 1 {
		t.Fatal("repeated prepare reserialized")
	}
	sdkFail(t, s, MethodSurfaceEvent, sdkChange("blocked"), CodeConflict)
	read := ReadOutputRequest{SessionID: "s", SaveID: req.SaveID, Offset: 3, Length: MaxChunkBytes}
	for range 2 {
		got := sdkCall[ReadOutputResult](t, s, MethodSurfaceReadOutput, read)
		if got.Offset != read.Offset || string(got.Data) != sdkText[3:] || !got.EOF {
			t.Fatalf("output %+v", got)
		}
	}
	read.Length++
	sdkFail(t, s, MethodSurfaceReadOutput, read, CodeLimit)
	finish := FinishSaveRequest{SessionID: "s", SaveID: req.SaveID, Outcome: "committed", SHA256: sdkHash("wrong")}
	sdkFail(t, s, MethodSurfaceFinishSave, finish, CodeValidation)
	finish.SHA256 = prepared.SHA256
	for range 2 {
		sdkCall[OKResult](t, s, MethodSurfaceFinishSave, finish)
	}
	read.Length = 1
	sdkFail(t, s, MethodSurfaceReadOutput, read, CodeExpired)
	sdkFail(t, s, MethodSurfacePrepareSave, req, CodeExpired)
	finish.Outcome = "aborted"
	finish.SHA256 = ""
	if _, e := sdkDispatch(s, MethodSurfaceFinishSave, finish); e == nil {
		t.Fatal("accepted conflicting outcome")
	}
	sdkCall[EventResult](t, s, MethodSurfaceEvent, sdkChange("next"))
	req.SaveID = "backup"
	req.Purpose = "backup"
	sdkFail(t, s, MethodSurfacePrepareSave, req, CodeStale)
	req.Revision = 1
	sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, req)
	finish.SaveID = req.SaveID
	for range 2 {
		sdkCall[OKResult](t, s, MethodSurfaceFinishSave, finish)
	}
	req.SaveID = "failed"
	p.model.onSave = func(context.Context, io.Writer) error {
		return fmt.Errorf("write: %w", &RPCError{Code: CodeLossy, Message: "can't preserve"})
	}
	sdkFail(t, s, MethodSurfacePrepareSave, req, CodeLossy)
	if p.model.events != 1 {
		t.Fatal("save changed model")
	}
}

func TestSDKCancellationAndPendingStatus(t *testing.T) {
	client, plugin := net.Pipe()
	defer client.Close()
	defer plugin.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	s, p := sdkReady(t, "edit")
	s.w = plugin
	entered := make(chan struct{})
	p.model.onEvent = func(ctx context.Context, _ EventRequest) (EventResult, error) {
		close(entered)
		<-ctx.Done()
		return EventResult{}, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(t.Context(), plugin) }()
	send := func(id int, method string, params any) {
		t.Helper()
		if err := WriteMessage(client, struct {
			JSONRPC string `json:"jsonrpc"`
			ID      int    `json:"id,omitempty"`
			Method  string `json:"method"`
			Params  any    `json:"params"`
		}{"2.0", id, method, params}); err != nil {
			t.Fatal(err)
		}
	}
	br := bufio.NewReader(client)
	recv := func(id int) RPCMessage {
		t.Helper()
		data, err := ReadMessage(br)
		if err != nil {
			t.Fatal(err)
		}
		var r RPCMessage
		if err = json.Unmarshal(data, &r); err != nil || string(r.ID) != fmt.Sprint(id) {
			t.Fatalf("response %s: %v", data, err)
		}
		return r
	}
	send(1, MethodSurfaceEvent, sdkChange("op"))
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("event not delivered")
	}
	send(2, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: "op"})
	var pending StatusResult
	if err := json.Unmarshal(recv(2).Result, &pending); err != nil || pending.Operation != "pending" || pending.StateID != "start" {
		t.Fatalf("pending status %+v, %v", pending, err)
	}
	send(0, MethodCancelRequest, map[string]int{"id": 1})
	if e := recv(1).Error; e == nil || e.Code != CodeCanceled {
		t.Fatalf("cancellation: %v", e)
	}
	sdkFail(t, s, MethodSurfaceEvent, sdkChange("op"), CodeCanceled)
	if got := sdkCall[StatusResult](t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: "op"}); got.Operation != "rejected" {
		t.Fatalf("canceled status %+v", got)
	}
	send(3, MethodShutdown, nil)
	if e := recv(3).Error; e != nil {
		t.Fatal(e)
	}
	if err := <-done; err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if p.model.closes != 1 || p.model.events != 1 {
		t.Fatalf("shutdown left model in unexpected state: %+v", p.model)
	}
}
