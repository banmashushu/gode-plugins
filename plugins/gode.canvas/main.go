// Command gode.canvas is a standalone Gode extension for .drawing files.
// It is built exclusively against the public plugin SDK and the Go stdlib.
package main

import (
	"context"
	"log"
	"os"
	"slices"
	"sync"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type plugin struct {
	gp.BaseHandler
	server    *gp.Server
	mu        sync.Mutex
	caps      []string
	activity  []string
	observers map[string]string
}

func (p *plugin) SetServer(s *gp.Server) { p.server = s }
func (p *plugin) Initialize(_ context.Context, req gp.InitParams) (gp.InitResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.ProtocolVersion != 1 || !slices.Contains(req.HostCapabilities, gp.CapabilitySurface) {
		return gp.InitResult{}, problem("请使用支持插件界面的 Gode")
	}
	p.caps = gp.NegotiateCapabilities(req.HostCapabilities, []string{gp.CapabilityMenus, gp.CapabilityKeybindings, gp.CapabilityWorkspaceList, gp.CapabilityWorkspacePick, gp.CapabilityStorage, gp.CapabilityEvents})
	return gp.InitResult{ProtocolVersion: 1, Version: "0.1.0", Name: "Diagram Canvas", Capabilities: slices.Clone(p.caps)}, nil
}

func (p *plugin) Open(ctx context.Context, r gp.OpenRequest, source gp.Snapshot) (gp.Session, gp.State, error) {
	if ctx.Err() != nil {
		return nil, gp.State{}, ctx.Err()
	}
	if r.ProviderID == "canvas" && (r.Mode == "edit" || r.Mode == "read") {
		return newDrawing(r, source)
	}
	if r.Mode == "panel" && r.Source == nil && source == nil {
		return p.panel(r)
	}
	return nil, gp.State{}, problem("不支持的画布入口")
}

func (p *plugin) ExecuteAction(_ context.Context, a gp.ActionExecuteParams) (gp.ActionExecuteResult, error) {
	target := map[string]string{"canvas.open": "canvas", "canvas.guide": "guide", "canvas.library": "library", "canvas.activity": "activity"}[a.ActionID]
	if target == "" {
		return gp.ActionExecuteResult{}, problem("未知命令")
	}
	if target == "canvas" && (a.Context == nil || a.Context.ProviderID != "canvas") {
		return gp.ActionExecuteResult{Toast: "请在文件树中右键选择 .drawing 文件。"}, nil
	}
	return gp.ActionExecuteResult{OpenSurface: &gp.SurfaceTarget{ProviderID: target}}, nil
}

func main() {
	p := new(plugin)
	s := gp.NewServer(os.Stdout, p)
	if err := s.RegisterSurface("canvas", p, gp.SurfaceOptions{Native: true, WebView: true, Canvas: true}); err != nil {
		log.Fatal(err)
	}
	for _, id := range []string{"library", "activity", "guide"} {
		if err := s.RegisterPanel(id, p); err != nil {
			log.Fatal(err)
		}
	}
	if err := s.Serve(context.Background(), os.Stdin); err != nil {
		log.Fatal(err)
	}
}
