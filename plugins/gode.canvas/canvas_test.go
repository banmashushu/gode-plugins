package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type memory struct{ *bytes.Reader }

func (m memory) SHA256() string { return "verified-by-sdk" }

func fixture(t *testing.T, renderer, mode string) (*drawing, []byte) {
	t.Helper()
	data, err := os.ReadFile("sample.drawing")
	if err != nil {
		t.Fatal(err)
	}
	s, st, err := new(plugin).Open(t.Context(), gp.OpenRequest{SessionID: "doc", ProviderID: "canvas", Renderer: renderer, Mode: mode, Source: &gp.Source{Kind: "bytes", Name: "sample.drawing"}}, memory{bytes.NewReader(data)})
	if err != nil || st.Revision != 0 {
		t.Fatal(st, err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s.(*drawing), data
}

func canvasView(t *testing.T, s *drawing, id string) gp.ViewResult {
	t.Helper()
	v, err := s.View(t.Context(), gp.ViewRequest{SessionID: "doc", ViewID: id, Revision: s.revision})
	if err != nil {
		t.Fatal(err)
	}
	if err = gp.ValidateSurfaceView(v, s.req.Renderer); err != nil {
		t.Fatal(err)
	}
	return v
}

func canvasEdit(t *testing.T, s *drawing, node, action, payload string) error {
	t.Helper()
	view := canvasView(t, s, "left")
	req := gp.EventRequest{SessionID: "doc", ViewID: "left", NodeID: node, Type: action, Payload: json.RawMessage(payload), ViewVersion: view.ViewVersion, BaseRevision: s.revision}
	if payload == "" {
		req.Payload = nil
	}
	_, err := s.Event(t.Context(), req)
	return err
}

func dump(t *testing.T, s *drawing) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := s.Serialize(t.Context(), s.revision, &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestCanvasSnapshotAndHistory(t *testing.T) {
	s, original := fixture(t, "webview", "edit")
	if !bytes.Equal(original, dump(t, s)) {
		t.Fatal("original bytes changed")
	}
	if err := canvasEdit(t, s, "page", "message", `{"op":"move","id":"check","x":311,"y":242}`); err != nil {
		t.Fatal(err)
	}
	moved := dump(t, s)
	if bytes.Equal(moved, original) || s.revision != 1 {
		t.Fatal("no move")
	}
	v := canvasView(t, s, "right")
	var board diagram
	if err := json.Unmarshal(v.Root.Props.Data, &board); err != nil || board.Nodes[1].X != 311 || board.Nodes[1].Y != 242 || len(board.Edges) != 6 {
		t.Fatal("split out of date", err)
	}
	for _, msg := range []string{`{"op":"run"}`, `{"op":"move","id":"absent","x":1,"y":1}`, `{"op":"move","id":"check","x":999999,"y":-1}`, `{"op":"rename","id":"start","label":" "}`, `{"op":"move","id":"start","x":3}`, `{"op":"connect","id":"start","to":"start"}`, `{"op":"delete","id":"done","path":"foo"}`} {
		if canvasEdit(t, s, "page", "message", msg) == nil || s.revision != 1 || !bytes.Equal(moved, dump(t, s)) {
			t.Errorf("invalid mutation %s", msg)
		}
	}
	if canvasEdit(t, s, "", "undo", "") != nil || !bytes.Equal(original, dump(t, s)) {
		t.Fatal("undo lost original")
	}
	if canvasEdit(t, s, "", "redo", "") != nil || !bytes.Equal(moved, dump(t, s)) {
		t.Fatal("redo mismatch")
	}
	if err := canvasEdit(t, s, "page", "message", `{"op":"delete","id":"check"}`); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(dump(t, s), &board); err != nil || len(board.Nodes) != 5 || len(board.Edges) != 3 {
		t.Fatal(board, err)
	}
}

func TestCanvasNativeFallbackAndReadOnly(t *testing.T) {
	s, _ := fixture(t, "native", "edit")
	if err := canvasEdit(t, s, "label", "change", `{"value":"客户下单"}`); err != nil {
		t.Fatal(err)
	}
	var board diagram
	if err := json.Unmarshal(dump(t, s), &board); err != nil || board.Nodes[0].Label != "客户下单" {
		t.Fatal(err, board)
	}
	for _, renderer := range []string{"native", "webview"} {
		ro, _ := fixture(t, renderer, "read")
		if canvasEdit(t, ro, "page", "message", `{"op":"delete","id":"check"}`) == nil || ro.Serialize(t.Context(), 0, io.Discard) == nil {
			t.Fatal("read-only changed")
		}
	}
}

func TestCanvasRejectsLossyInputs(t *testing.T) {
	for _, raw := range []string{`{"version":2}`, `{"version":1,"version":1,"title":"T","nodes":[],"edges":[]}`, `{"version":1,"title":"T","nodes":[],"edges":[],"extra":true}`, `{"version":1,"title":"T","nodes":[],"edges":[{"from":"x","to":"y"}]}`, `{"version":1,"title":"T","nodes":[],"edges":[]}{}`} {
		if _, _, err := new(plugin).Open(t.Context(), gp.OpenRequest{SessionID: "doc", ProviderID: "canvas", Renderer: "webview", Mode: "edit", Source: &gp.Source{Kind: "bytes", Name: "file.drawing"}}, memory{bytes.NewReader([]byte(raw))}); err == nil {
			t.Fatal("accepted", raw)
		}
	}
}

func TestCanvasUnicodeAndBlankFile(t *testing.T) {
	for _, raw := range []string{`{"version":1,"title":"\ud800","nodes":[],"edges":[]}`, `{"version":1,"title":"\udf00","nodes":[],"edges":[]}`} {
		if _, _, err := new(plugin).Open(t.Context(), gp.OpenRequest{SessionID: "doc", ProviderID: "canvas", Renderer: "native", Mode: "edit", Source: &gp.Source{Kind: "bytes", Name: "bad.drawing"}}, memory{bytes.NewReader([]byte(raw))}); err == nil {
			t.Fatal("accepted text which cannot round-trip")
		}
	}
	var d diagram
	for _, raw := range []string{`{"version":1,"title":"\ud83c\udf31","nodes":[],"edges":[]}`, `{"version":1,"title":"\\ud800","nodes":[],"edges":[]}`} {
		if err := strictJSON([]byte(raw), &d); err != nil {
			t.Fatal("valid escape", err)
		}
	}
	s, _, err := new(plugin).Open(t.Context(), gp.OpenRequest{SessionID: "doc", ProviderID: "canvas", Renderer: "webview", Mode: "edit", Source: &gp.Source{Kind: "bytes", Name: "new.drawing"}}, memory{bytes.NewReader(nil)})
	if err != nil {
		t.Fatal(err)
	}
	draw := s.(*drawing)
	if err = canvasEdit(t, draw, "page", "message", `{"op":"add","x":12,"y":30,"label":"🌱"}`); err != nil {
		t.Fatal(err)
	}
	if err = canvasEdit(t, draw, "page", "message", `{"op":"add","x":150,"y":40}`); err != nil {
		t.Fatal(err)
	}
	if err = canvasEdit(t, draw, "page", "message", `{"op":"connect","id":"n1","to":"n2"}`); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(dump(t, draw), &d); err != nil || len(d.Edges) != 1 || d.Nodes[0].Label != "🌱" {
		t.Fatal(err, d)
	}
	for range 3 {
		if err = canvasEdit(t, draw, "", "undo", ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(dump(t, draw)) != 0 {
		t.Fatal("empty file did not round-trip")
	}
}
