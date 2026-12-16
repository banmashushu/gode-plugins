package godeplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

type eventObserver struct {
	BaseHandler
	events  []WorkspaceEvent
	changes []Subscriptions
}

func (p *eventObserver) SubscriptionsChanged(_ context.Context, list Subscriptions) {
	p.changes = append(p.changes, list)
}

func (p *eventObserver) WorkspaceEvent(_ context.Context, evt WorkspaceEvent) {
	p.events = append(p.events, evt)
}

func TestSubscriptionNegotiationScopeAndOrdering(t *testing.T) {
	p := new(eventObserver)
	var wire bytes.Buffer
	s := NewServer(&wire, p)
	if err := s.RegisterPanel("list", &testPanel{}); err != nil {
		t.Fatal(err)
	}
	if s.Invalidate(Invalidation{SessionID: "s", Refresh: "view"}) == nil {
		t.Fatal("pre-handshake invalidation")
	}
	init := InitParams{ProtocolVersion: 1, HostCapabilities: []string{CapabilitySurface, CapabilityPanel, CapabilityNative, CapabilityEvents}}
	sdkCall[InitResult](t, s, MethodInitialize, init)
	sub := Subscription{ID: "id", Topic: "theme.changed", Scope: "window", ScopeID: "here"}
	var receiver eventReceiver
	deliver := func(method string, v any) {
		b, _ := json.Marshal(v)
		receiver.dispatch(t.Context(), s, p, RPCMessage{Method: method, Params: b})
	}
	deliver(MethodSubscriptions, Subscriptions{Subscriptions: []Subscription{sub}})
	e := WorkspaceEvent{SubscriptionID: sub.ID, Topic: sub.Topic, ScopeID: sub.ScopeID, Seq: 1, Origin: "host", Payload: json.RawMessage(`{"dark":true}`)}
	deliver(MethodWorkspaceEvent, e)
	deliver(MethodWorkspaceEvent, e)
	e.Seq = 2
	e.ScopeID = "other"
	deliver(MethodWorkspaceEvent, e)
	e.Seq = 3
	e.ScopeID = "here"
	deliver(MethodWorkspaceEvent, e)
	deliver(MethodSubscriptions, Subscriptions{Subscriptions: []Subscription{}})
	e.Seq = 4
	deliver(MethodWorkspaceEvent, e)
	if len(p.changes) != 2 || len(p.events) != 2 || p.events[0].Resync || !p.events[1].Resync {
		t.Fatalf("unexpected events %+v", p.events)
	}
	if s.Invalidate(Invalidation{SessionID: "s", Refresh: "save"}) == nil {
		t.Fatal("invalid refresh")
	}
	if err := s.Invalidate(Invalidation{SessionID: "s", Refresh: "data"}); err != nil || !bytes.Contains(wire.Bytes(), []byte(MethodSurfaceInvalidate)) {
		t.Fatal("no invalidate", err)
	}
}

func TestEffectShapeAndGestures(t *testing.T) {
	e := EventRequest{Type: "activate", NodeID: "button"}
	caps := []string{CapabilityWorkspacePick, CapabilityWorkspaceList, CapabilityStorage}
	for _, req := range []Effect{
		{ID: "request", Type: "workspace.pick", Mode: "read", Extensions: []string{".md"}},
		{ID: "request", Type: "workspace.list", RootID: "one", Path: "a/b", Limit: 25},
		{ID: "request", Type: "storage.set", Key: "compact", Value: "yes"},
	} {
		if err := ValidateEffects(e, []Effect{req}, caps); err != nil {
			t.Fatal(err)
		}
		if ValidateEffects(e, []Effect{req, req}, caps) == nil || ValidateEffects(e, []Effect{req}, nil) == nil || ValidateEffects(EventRequest{Type: "message", NodeID: "page"}, []Effect{req}, caps) == nil {
			t.Fatal("unsafe effect")
		}
	}
	for _, req := range []Effect{
		{ID: "x", Type: "workspace.pick", Mode: "edit", Extensions: []string{".ini"}},
		{ID: "x", Type: "workspace.pick", Mode: "read", Extensions: []string{"*"}},
		{ID: "x", Type: "workspace.list", RootID: "one", Path: "a/../b"},
		{ID: "x", Type: "workspace.list", Limit: 101},
		{ID: "x", Type: "storage.delete", Key: "../other"},
		{ID: "x", Type: "unknown"},
	} {
		if ValidateEffects(e, []Effect{req}, caps) == nil {
			t.Errorf("accepted %+v", req)
		}
	}
}
