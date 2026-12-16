package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestPanelEffectsAndActivity(t *testing.T) {
	p := new(plugin)
	caps := []string{gp.CapabilitySurface, gp.CapabilityWorkspaceList, gp.CapabilityWorkspacePick, gp.CapabilityStorage, gp.CapabilityEvents}
	_, err := p.Initialize(t.Context(), gp.InitParams{ProtocolVersion: 1, HostCapabilities: caps})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"guide", "activity", "library"} {
		s, _, err := p.Open(t.Context(), gp.OpenRequest{SessionID: id, ProviderID: id, Mode: "panel", Renderer: "native"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close(context.Background())
		view := func() gp.ViewResult {
			v, err := s.View(t.Context(), gp.ViewRequest{SessionID: id, ViewID: "main"})
			if err != nil || gp.ValidateView(v) != nil {
				t.Fatal("invalid panel", id, err, gp.ValidateView(v))
			}
			return v
		}
		v := view()
		if id == "activity" {
			p.WorkspaceEvent(t.Context(), gp.WorkspaceEvent{Topic: "document.saved", Seq: 3, Payload: json.RawMessage(`{"documentId":"/secret/file"}`)})
			data, _ := json.Marshal(view())
			if strings.Contains(string(data), "secret") || !strings.Contains(string(data), "保存") {
				t.Fatal(string(data))
			}
		}
		if id != "library" {
			continue
		}
		req := gp.EventRequest{SessionID: id, ViewID: "main", NodeID: "roots", Type: "activate", ViewVersion: v.ViewVersion}
		ev, err := s.Event(t.Context(), req)
		if err != nil || len(ev.RequestedEffects()) != 1 || ev.RequestedEffects()[0].Type != "workspace.list" {
			t.Fatal(ev, err)
		}
		err = s.(gp.EffectReceiver).EffectResult(t.Context(), gp.EffectResult{Status: "ok", EffectID: "list", Result: json.RawMessage(`{"entries":[{"id":"x","kind":"root","name":"project"}]}`)})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(view())
		if !strings.Contains(string(data), "project") {
			t.Fatal(string(data))
		}
	}
}
