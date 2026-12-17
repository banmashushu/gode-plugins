// Command gode.pixeldemo demonstrates pure-Go native pixel rendering via ui.bitmap/1.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"log"
	"math"
	"os"
	"slices"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type pixelPlugin struct {
	gp.BaseHandler
}

func (p *pixelPlugin) Initialize(_ context.Context, req gp.InitParams) (gp.InitResult, error) {
	if req.ProtocolVersion != 1 || !slices.Contains(req.HostCapabilities, gp.CapabilitySurface) {
		return gp.InitResult{}, &gp.RPCError{Code: gp.CodeUnsupported, Message: "Host does not support plugin surfaces"}
	}
	return gp.InitResult{ProtocolVersion: 1, Version: "0.1.0", Name: "Pixel Lab"}, nil
}

func (p *pixelPlugin) ExecuteAction(_ context.Context, a gp.ActionExecuteParams) (gp.ActionExecuteResult, error) {
	if a.ActionID == "pixeldemo.open" {
		return gp.ActionExecuteResult{OpenSurface: &gp.SurfaceTarget{ProviderID: "fractal"}}, nil
	}
	return gp.ActionExecuteResult{}, &gp.RPCError{Code: gp.CodeValidation, Message: "Unknown command"}
}

func (p *pixelPlugin) Open(_ context.Context, req gp.OpenRequest, _ gp.Snapshot) (gp.Session, gp.State, error) {
	if req.ProviderID != "fractal" || req.Mode != "panel" {
		return nil, gp.State{}, &gp.RPCError{Code: gp.CodeValidation, Message: "Unsupported pixel demo entry"}
	}
	s := &fractalSession{
		req:      req,
		centerX:  -0.5,
		centerY:  0.0,
		span:     3.0,
		frameSeq: 1,
		version:  1,
	}
	return s, gp.State{Revision: 0, StateID: "panel"}, nil
}

type fractalSession struct {
	req      gp.OpenRequest
	centerX  float64
	centerY  float64
	span     float64
	frameSeq uint64
	version  uint64
}

func (s *fractalSession) View(_ context.Context, req gp.ViewRequest) (gp.ViewResult, error) {
	if req.SessionID != s.req.SessionID || req.Revision != 0 {
		return gp.ViewResult{}, &gp.RPCError{Code: gp.CodeStale, Message: "Stale view request"}
	}
	root := &gp.Node{
		ID:    "root",
		Type:  "column",
		Props: gp.NodeProps{Gap: 8, Padding: 10},
		Children: []gp.Node{
			{
				ID:    "bar",
				Type:  "row",
				Props: gp.NodeProps{Gap: 8},
				Children: []gp.Node{
					{ID: "info", Type: "text", Props: gp.NodeProps{
						Text: fmt.Sprintf("Mandelbrot · 中心 (%.4f, %.4f) · 缩放 %.1fx（点击定位，滚轮缩放）", s.centerX, s.centerY, 3.0/s.span),
						Tone: "accent",
					}},
					{ID: "reset", Type: "button", Props: gp.NodeProps{Text: "重置视角"}, Events: []string{"activate"}},
				},
			},
			{
				ID:     "viewport",
				Type:   "bitmap",
				Events: []string{"bitmap.pointer", "bitmap.wheel"},
				Props: gp.NodeProps{
					Grow: 1,
					Bitmap: &gp.BitmapProps{
						Label:       "Mandelbrot Fractal",
						Fit:         "contain",
						Interactive: true,
						FrameSeq:    s.frameSeq,
						MinHeight:   360,
					},
				},
			},
		},
	}
	return gp.ViewResult{Revision: 0, ViewVersion: s.version, Root: root}, nil
}

func (s *fractalSession) RenderBitmap(ctx context.Context, req gp.BitmapRenderRequest, dst *image.RGBA) (gp.BitmapFrameMeta, error) {
	w, h := req.PixelWidth, req.PixelHeight
	if w <= 0 || h <= 0 {
		return gp.BitmapFrameMeta{}, &gp.RPCError{Code: gp.CodeValidation, Message: "Invalid bitmap dimensions"}
	}
	aspect := float64(w) / float64(h)
	spanX := s.span * aspect
	spanY := s.span
	minX := s.centerX - spanX/2
	minY := s.centerY - spanY/2
	const maxIter = 48

	for py := 0; py < h; py++ {
		if py&15 == 0 && ctx.Err() != nil {
			return gp.BitmapFrameMeta{}, ctx.Err()
		}
		ci := minY + (float64(py)+0.5)/float64(h)*spanY
		for px := 0; px < w; px++ {
			cr := minX + (float64(px)+0.5)/float64(w)*spanX
			zr, zi := 0.0, 0.0
			iter := 0
			for iter < maxIter && zr*zr+zi*zi <= 4.0 {
				zr, zi = zr*zr-zi*zi+cr, 2*zr*zi+ci
				iter++
			}
			dst.SetRGBA(px, py, fractalPalette(iter, maxIter, req.Dark))
		}
	}
	return gp.BitmapFrameMeta{Width: w, Height: h}, nil
}

func fractalPalette(iter, maxIter int, dark bool) color.RGBA {
	if iter >= maxIter {
		if dark {
			return color.RGBA{R: 15, G: 23, B: 42, A: 255}
		}
		return color.RGBA{R: 30, G: 41, B: 59, A: 255}
	}
	t := float64(iter) / float64(maxIter)
	r := uint8(math.Min(255, math.Max(0, 9*(1-t)*t*t*t*255)))
	g := uint8(math.Min(255, math.Max(0, 15*(1-t)*(1-t)*t*t*255)))
	b := uint8(math.Min(255, math.Max(0, 8.5*(1-t)*(1-t)*(1-t)*t*255)))
	if !dark {
		r = uint8(255 - int(255-r)*3/4)
		g = uint8(255 - int(255-g)*3/4)
		b = uint8(255 - int(255-b)*3/4)
	}
	return color.RGBA{R: r, G: g, B: b, A: 255}
}

func (s *fractalSession) Event(_ context.Context, req gp.EventRequest) (gp.EventResult, error) {
	if req.SessionID != s.req.SessionID || req.ViewVersion != s.version {
		return gp.EventResult{}, &gp.RPCError{Code: gp.CodeStale, Message: "Stale fractal view"}
	}
	switch {
	case req.NodeID == "reset" && req.Type == "activate":
		s.centerX, s.centerY, s.span = -0.5, 0.0, 3.0
	case req.NodeID == "viewport" && req.Type == "bitmap.pointer":
		var p gp.BitmapPointerPayload
		if err := json.Unmarshal(req.Payload, &p); err != nil {
			return gp.EventResult{}, &gp.RPCError{Code: gp.CodeValidation, Message: "Invalid pointer payload"}
		}
		if p.FrameSeq != s.frameSeq {
			return gp.EventResult{}, &gp.RPCError{Code: gp.CodeStale, Message: "Stale frameSeq"}
		}
		// Pure coordinate recentering without mutating state in RenderBitmap (M4).
		const refLogicalW, refLogicalH = 640.0, 480.0
		u := math.Min(1, math.Max(0, float64(p.X)/refLogicalW))
		v := math.Min(1, math.Max(0, float64(p.Y)/refLogicalH))
		s.centerX += (u - 0.5) * s.span * 0.6
		s.centerY += (v - 0.5) * s.span * 0.6
		if p.Action == "dblclick" {
			s.span = math.Max(1e-5, s.span*0.5)
		} else if p.Action == "contextMenu" {
			s.span = math.Min(6.0, s.span*1.6)
		} else {
			s.span = math.Max(1e-5, s.span*0.8)
		}
	case req.NodeID == "viewport" && req.Type == "bitmap.wheel":
		var p gp.BitmapWheelPayload
		if err := json.Unmarshal(req.Payload, &p); err != nil {
			return gp.EventResult{}, &gp.RPCError{Code: gp.CodeValidation, Message: "Invalid wheel payload"}
		}
		if p.FrameSeq != s.frameSeq {
			return gp.EventResult{}, &gp.RPCError{Code: gp.CodeStale, Message: "Stale frameSeq"}
		}
		factor := 1.0
		if p.Zoom > 0 {
			factor = 1.0 / float64(p.Zoom)
		} else if p.DY != 0 {
			factor = math.Exp(float64(p.DY) * 0.005)
		}
		s.span = math.Min(6.0, math.Max(1e-5, s.span*factor))
	default:
		return gp.EventResult{}, &gp.RPCError{Code: gp.CodeValidation, Message: "Unsupported event"}
	}
	s.frameSeq++
	s.version++
	return gp.EventResult{
		OpID:        req.OpID,
		State:       gp.State{Revision: 0, StateID: "panel"},
		ViewVersion: s.version,
		Refresh:     "view",
	}, nil
}

func (s *fractalSession) Close(context.Context) error { return nil }

func main() {
	p := &pixelPlugin{}
	s := gp.NewServer(os.Stdout, p)
	if err := s.RegisterSurface("fractal", p, gp.SurfaceOptions{Panel: true, Native: true, Bitmap: true, BitmapSHM: true}); err != nil {
		log.Fatal(err)
	}
	if err := s.Serve(context.Background(), os.Stdin); err != nil {
		log.Fatal(err)
	}
}
