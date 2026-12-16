package godeplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"testing"
)

type testPanel struct {
	sdkModel
	effects []EffectResult
	opens   int
}

func (p *testPanel) Open(_ context.Context, req OpenRequest, src Snapshot) (Session, State, error) {
	if src != nil || req.Source != nil || req.Mode != "panel" {
		panic("panel received file")
	}
	p.opens++
	return p, State{StateID: "panel"}, nil
}

func (p *testPanel) View(context.Context, ViewRequest) (ViewResult, error) {
	return ViewResult{ViewVersion: 1, Root: &Node{ID: "list", Type: "button", Events: []string{"activate"}, Props: NodeProps{Text: "List"}}}, nil
}

func (p *testPanel) Event(context.Context, EventRequest) (EventResult, error) {
	p.events++
	return EventResult{State: State{StateID: "panel"}, Refresh: "none", Effects: &EffectList{{ID: "read", Type: "workspace.list"}}}, nil
}

func (p *testPanel) EffectResult(_ context.Context, res EffectResult) error {
	p.effects = append(p.effects, res)
	return nil
}

type panelHandler struct{ BaseHandler }

func (panelHandler) Initialize(context.Context, InitParams) (InitResult, error) {
	return InitResult{ProtocolVersion: 1, Capabilities: []string{CapabilityWorkspaceList, CapabilityMenus}}, nil
}

func TestPanelSDKNoSnapshotOrFileAuthority(t *testing.T) {
	p := new(testPanel)
	s := NewServer(io.Discard, panelHandler{})
	if err := s.RegisterPanel("inventory", p); err != nil {
		t.Fatal(err)
	}
	if s.RegisterEditor("inventory", p) == nil {
		t.Fatal("ambiguous provider")
	}
	params := InitParams{ProtocolVersion: 1, HostCapabilities: []string{CapabilitySurface, CapabilityEditor, CapabilityNative, CapabilityPanel, CapabilityWorkspaceList, CapabilityMenus}}
	res := sdkCall[InitResult](t, s, MethodInitialize, params)
	if !slices.Contains(res.Capabilities, CapabilityPanel) || slices.Contains(res.Capabilities, CapabilityEditor) {
		t.Fatal(res.Capabilities)
	}
	bad := sdkOpen("read", sdkText)
	bad.ProviderID = "inventory"
	sdkFail(t, s, MethodSurfaceOpen, bad, CodeUnsupported)
	bad.Mode = "panel"
	sdkFail(t, s, MethodSurfaceOpen, bad, CodeUnsupported)
	bad.Source = nil
	opened := sdkCall[OpenResult](t, s, MethodSurfaceOpen, bad)
	if opened.Status != "ready" || opened.State == nil || opened.State.StateID != "panel" || p.opens != 1 {
		t.Fatalf("%+v", opened)
	}
	sdkFail(t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte("data")}, CodeForbidden)
	sdkFail(t, s, MethodSurfacePrepareSave, PrepareSaveRequest{SessionID: "s", SaveID: "x"}, CodeForbidden)
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "right"})
	event := EventRequest{SessionID: "s", ViewID: "right", NodeID: "list", Type: "activate", OpID: "click", ViewVersion: 1}
	for range 2 {
		result := sdkCall[EventResult](t, s, MethodSurfaceEvent, event)
		if len(result.RequestedEffects()) != 1 || result.RequestedEffects()[0].ID != "read" || p.events != 1 {
			t.Fatalf("replay %v", result)
		}
	}
	result := EffectResult{SessionID: "s", ViewID: "right", OpID: "click", EffectID: "read", Status: "ok", Result: json.RawMessage(`{"roots":[]}`)}
	wrong := result
	wrong.ViewID = "other"
	sdkFail(t, s, MethodSurfaceEffectResult, wrong, CodeExpired)
	for range 2 {
		sdkCall[OKResult](t, s, MethodSurfaceEffectResult, result)
	}
	if len(p.effects) != 1 {
		t.Fatal("duplicate effect")
	}
	changed := result
	changed.Status = "denied"
	changed.Result = nil
	sdkFail(t, s, MethodSurfaceEffectResult, changed, CodeConflict)
	sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s"})
	if p.closes != 1 {
		t.Fatal("panel leaked")
	}
}

type testPage struct{ sdkModel }

func (p *testPage) Open(_ context.Context, req OpenRequest, src Snapshot) (Session, State, error) {
	return p, State{StateID: "start"}, nil
}

func (p *testPage) View(_ context.Context, req ViewRequest) (ViewResult, error) {
	return ViewResult{Revision: req.Revision, ViewVersion: 1, Root: &Node{Type: "webview", ID: "page", Props: NodeProps{Data: json.RawMessage(`{"title":"<script>"}`)}, Events: []string{"message"}}}, nil
}

func TestWebSurfaceNegotiationAndReadOnly(t *testing.T) {
	for _, mode := range []string{"read", "edit"} {
		s := NewServer(io.Discard, BaseHandler{})
		model := new(testPage)
		if err := s.RegisterSurface("form", model, SurfaceOptions{WebView: true}); err != nil {
			t.Fatal(err)
		}
		caps := []string{CapabilityWebView, CapabilitySurface, CapabilityPanel, CapabilityEditor, CapabilityNative}
		res := sdkCall[InitResult](t, s, MethodInitialize, InitParams{ProtocolVersion: 1, HostCapabilities: caps})
		if !slices.Contains(res.Capabilities, CapabilityWebView) || slices.Contains(res.Capabilities, CapabilityNative) {
			t.Fatal(res.Capabilities)
		}
		req := sdkOpen(mode, sdkText)
		sdkFail(t, s, MethodSurfaceOpen, req, CodeUnsupported)
		req.Renderer = "webview"
		sdkCall[OpenResult](t, s, MethodSurfaceOpen, req)
		sdkCall[LoadResult](t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText), Last: true})
		tree := sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "first"})
		if ValidateView(tree) == nil || ValidateSurfaceView(tree, "webview") != nil {
			t.Fatal("cross-renderer tree")
		}
		e := EventRequest{SessionID: "s", ViewID: "first", ViewVersion: 1, NodeID: "page", Type: "message", Payload: json.RawMessage(`{"value":"ok"}`), OpID: "o"}
		if mode == "read" {
			sdkFail(t, s, MethodSurfaceEvent, e, CodeForbidden)
			if model.events != 0 {
				t.Fatal("read-only page mutated")
			}
		} else {
			if res := sdkCall[EventResult](t, s, MethodSurfaceEvent, e); res.Revision != 1 {
				t.Fatal(res)
			}
		}
		sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s"})
	}
}

func TestWebDataBoundaries(t *testing.T) {
	node := &Node{ID: "page", Type: "webview", Events: []string{"message"}, Props: NodeProps{Data: json.RawMessage(`{}`)}}
	v := ViewResult{Root: node, ViewVersion: 1}
	if ValidateSurfaceView(v, "native") == nil || ValidateSurfaceView(v, "webview") != nil {
		t.Fatal("web boundary")
	}
	for _, payload := range [][]byte{nil, []byte("null"), []byte("[]"), []byte("{"), bytes.Repeat([]byte(" "), MaxWebMessageBytes+1)} {
		if ValidateEvent(node, EventRequest{Type: "message", NodeID: "page", Payload: payload}, false) == nil {
			t.Fatal("invalid web payload")
		}
	}
	node.Children = []Node{{Type: "text", ID: "bad"}}
	if ValidateSurfaceView(v, "webview") == nil {
		t.Fatal("accepted nested controls")
	}
}

func TestProviderInventoryIsNegotiatedAndScoped(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		s := NewServer(io.Discard, BaseHandler{})
		if err := s.RegisterGridEditor("table", new(sdkProvider)); err != nil {
			t.Fatal(err)
		}
		if err := s.RegisterSurface("page", new(sdkProvider), SurfaceOptions{Panel: true, WebView: true}); err != nil {
			t.Fatal(err)
		}
		init := InitParams{ProtocolVersion: 1, HostCapabilities: []string{CapabilitySurface, CapabilityEditor, CapabilityPanel, CapabilityNative, CapabilityGrid, CapabilityWebView}}
		if enabled {
			init.HostCapabilities = append(init.HostCapabilities, CapabilityProviders)
		}
		res := sdkCall[InitResult](t, s, MethodInitialize, init)
		if !enabled {
			if res.SurfaceProviders != nil || slices.Contains(res.Capabilities, CapabilityProviders) {
				t.Fatal("legacy peer received inventory")
			}
			continue
		}
		if !slices.Contains(res.Capabilities, CapabilityProviders) || len(res.SurfaceProviders) != 2 ||
			res.SurfaceProviders["table"] != (SurfaceOptions{Native: true, Grid: true}) || res.SurfaceProviders["page"] != (SurfaceOptions{Panel: true, WebView: true}) {
			t.Fatalf("wrong registration inventory: %+v", res)
		}
	}
}
