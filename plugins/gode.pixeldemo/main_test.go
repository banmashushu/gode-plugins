package main

import (
	"context"
	"encoding/json"
	"image"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestPixelDemoRenderAndInteraction(t *testing.T) {
	p := &pixelPlugin{}
	caps := gp.CapabilityList{gp.CapabilityNative, gp.CapabilityBitmap}
	rawSess, st, err := p.Open(context.Background(), gp.OpenRequest{
		SessionID:          "pix1",
		ProviderID:         "fractal",
		Mode:               "panel",
		Renderer:           "native",
		RenderCapabilities: &caps,
	}, nil)
	if err != nil || st.StateID != "panel" {
		t.Fatalf("open: %v %+v", err, st)
	}
	s := rawSess.(*fractalSession)

	v, err := s.View(context.Background(), gp.ViewRequest{SessionID: "pix1", ViewID: "main", Revision: 0})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	if err := gp.ValidateSurfaceViewWithCapabilities(v, "native", []string{gp.CapabilityNative, gp.CapabilityBitmap}); err != nil {
		t.Fatalf("validate view: %v", err)
	}

	req := gp.BitmapRenderRequest{
		SessionID: "pix1", ViewID: "main", NodeID: "viewport",
		Revision: 0, ViewVersion: v.ViewVersion, FrameSeq: 1,
		LogicalWidth: 64, LogicalHeight: 48, PixelWidth: 128, PixelHeight: 96, Scale: 2, Dark: true,
	}
	dst := image.NewRGBA(image.Rect(0, 0, req.PixelWidth, req.PixelHeight))
	meta, err := s.RenderBitmap(context.Background(), req, dst)
	if err != nil || meta.Width != 128 || meta.Height != 96 {
		t.Fatalf("RenderBitmap: %+v err=%v", meta, err)
	}

	origX, origY := s.centerX, s.centerY
	ptrRaw, _ := json.Marshal(gp.BitmapPointerPayload{FrameSeq: 1, Action: "click", Button: "left", X: 16, Y: 12, PixelX: 32, PixelY: 24, Scale: 2})
	evRes, err := s.Event(context.Background(), gp.EventRequest{
		SessionID: "pix1", ViewID: "main", OpID: "op1",
		BaseRevision: 0, ViewVersion: v.ViewVersion, NodeID: "viewport", Type: "bitmap.pointer", Payload: ptrRaw,
	})
	if err != nil || evRes.Refresh != "view" || s.frameSeq != 2 {
		t.Fatalf("pointer event: %+v err=%v frameSeq=%d", evRes, err, s.frameSeq)
	}
	if s.centerX == origX || s.centerY == origY {
		t.Fatalf("expected off-center click to recenter fractal view: before=(%v,%v) after=(%v,%v)", origX, origY, s.centerX, s.centerY)
	}
}
