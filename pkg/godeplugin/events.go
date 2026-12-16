package godeplugin

import (
	"context"
	"encoding/json"
	"slices"
)

const MaxEventQueue = 256

type Subscription struct {
	ID      string `json:"subscriptionId"`
	Topic   string `json:"topic"`
	Scope   string `json:"scope"`
	ScopeID string `json:"scopeId"`
}

type Subscriptions struct {
	Subscriptions []Subscription `json:"subscriptions"`
}

type WorkspaceEvent struct {
	SubscriptionID string          `json:"subscriptionId"`
	Seq            uint64          `json:"seq"`
	Topic          string          `json:"topic"`
	ScopeID        string          `json:"scopeId"`
	Origin         string          `json:"origin"`
	Payload        json.RawMessage `json:"payload"`
	Resync         bool            `json:"resync,omitempty"`
}

type Invalidation struct {
	SessionID string `json:"sessionId"`
	ViewID    string `json:"viewId,omitempty"`
	Revision  uint64 `json:"revision"`
	Refresh   string `json:"refresh"`
}

func (i Invalidation) Valid() bool {
	return ValidSurfaceID(i.SessionID) && (i.ViewID == "" || ValidSurfaceID(i.ViewID)) && i.Revision <= 1<<53-1 && (i.Refresh == "data" || i.Refresh == "view")
}

// EventHandler receives replace-all subscriptions and ordered, advisory
// changes. Callbacks run on a separate worker, never inside an editor gate.
// Synchronize shared state with session callbacks before invalidating a view.
type EventHandler interface {
	SubscriptionsChanged(context.Context, Subscriptions)
	WorkspaceEvent(context.Context, WorkspaceEvent)
}

func (s *Server) hasEvents() bool {
	s.editors.mu.Lock()
	defer s.editors.mu.Unlock()
	return s.editors.negotiated && slices.Contains(s.editors.caps, CapabilityEvents)
}

// Invalidate only requests a view refresh. The host decides if that session
// and revision are still current. This cannot acknowledge a mutation.
func (s *Server) Invalidate(req Invalidation) error {
	if !s.hasEvents() || !req.Valid() {
		return viewError(CodeForbidden, "Invalid or unnegotiated refresh")
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return WriteMessage(s.w, RPCMessage{JSONRPC: "2.0", Method: MethodSurfaceInvalidate, Params: raw})
}

type eventSource struct {
	subscription Subscription
	seq          uint64
}

type eventReceiver struct{ current map[string]eventSource }

func (r *eventReceiver) dispatch(ctx context.Context, s *Server, h EventHandler, req RPCMessage) {
	if !s.hasEvents() || len(req.ID) != 0 || len(req.Params) > MaxViewBytes {
		return
	}
	switch req.Method {
	case MethodSubscriptions:
		var set Subscriptions
		if json.Unmarshal(req.Params, &set) != nil || set.Subscriptions == nil || len(set.Subscriptions) > MaxEventQueue {
			return
		}
		next := make(map[string]eventSource, len(set.Subscriptions))
		for _, sub := range set.Subscriptions {
			if !ValidSurfaceID(sub.ID) || !ValidSurfaceID(sub.Topic) || !ValidSurfaceID(sub.ScopeID) || next[sub.ID].subscription.ID != "" {
				return
			}
			prev := r.current[sub.ID]
			if prev.subscription != sub {
				prev = eventSource{subscription: sub}
			}
			next[sub.ID] = prev
		}
		r.current = next
		h.SubscriptionsChanged(ctx, set)
	case MethodWorkspaceEvent:
		var e WorkspaceEvent
		if json.Unmarshal(req.Params, &e) != nil || !validJSONObject(e.Payload, MaxEffectBytes) {
			return
		}
		state, ok := r.current[e.SubscriptionID]
		if !ok || state.subscription.ScopeID != e.ScopeID || state.subscription.Topic != e.Topic || e.Seq <= state.seq {
			return
		}
		e.Resync = e.Resync || e.Seq != state.seq+1
		state.seq = e.Seq
		r.current[e.SubscriptionID] = state
		h.WorkspaceEvent(ctx, e)
	}
}
