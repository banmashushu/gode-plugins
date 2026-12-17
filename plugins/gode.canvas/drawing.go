package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const (
	maxNodes        = 200
	maxEdges        = 500
	maxCoordinate   = 8000
	maxDrawingBytes = 256 << 10
)

type node struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	X     int    `json:"x"`
	Y     int    `json:"y"`
}

type edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

type diagram struct {
	Version int    `json:"version"`
	Title   string `json:"title"`
	Nodes   []node `json:"nodes"`
	Edges   []edge `json:"edges"`
}

var key = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,47}$`)
var kinds = []gp.Option{{ID: "start", Title: "开始"}, {ID: "step", Title: "步骤"}, {ID: "decision", Title: "判断"}, {ID: "note", Title: "等待"}, {ID: "end", Title: "完成"}}

func problem(text string) error { return &gp.RPCError{Code: gp.CodeValidation, Message: text} }
func labelOK(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 80 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (d diagram) validate() error {
	if d.Version != 1 || !labelOK(d.Title) || d.Nodes == nil || d.Edges == nil || len(d.Nodes) > maxNodes || len(d.Edges) > maxEdges {
		return problem("画布格式、标题或大小不受支持")
	}
	ids := map[string]bool{}
	for _, n := range d.Nodes {
		if ids[n.ID] || !key.MatchString(n.ID) || !labelOK(n.Label) || n.X < 0 || n.Y < 0 || n.X > maxCoordinate || n.Y > maxCoordinate ||
			!slices.ContainsFunc(kinds, func(t gp.Option) bool { return t.ID == n.Kind }) {
			return problem("节点的名称、类型、坐标或标识无效")
		}
		ids[n.ID] = true
	}
	links := map[[2]string]bool{}
	for _, link := range d.Edges {
		pair := [2]string{link.From, link.To}
		if links[pair] || !ids[link.From] || !ids[link.To] || link.From == link.To || link.Label != "" && !labelOK(link.Label) {
			return problem("连接无效或重复")
		}
		links[pair] = true
	}
	return nil
}

// Reject duplicate and case-aliased keys rather than silently overwriting
// them during decoding. The file format is deliberately small and versioned.
func strictJSON(raw []byte, v any) error {
	if !utf8.Valid(raw) || !json.Valid(raw) || !pairedSurrogates(raw) {
		return errors.New("invalid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var check func(int) error
	check = func(depth int) error {
		if depth > 12 {
			return errors.New("nesting limit")
		}
		token, err := dec.Token()
		if err != nil {
			return err
		}
		if delim, ok := token.(json.Delim); ok {
			names := map[string]bool{}
			for dec.More() {
				if delim == '{' {
					t, err := dec.Token()
					if err != nil {
						return err
					}
					name, ok := t.(string)
					if !ok || names[name] || name != strings.ToLower(name) {
						return errors.New("duplicate or ambiguous field")
					}
					names[name] = true
				}
				if err = check(depth + 1); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
		if token == nil {
			return errors.New("unexpected null")
		}
		return nil
	}
	if err := check(0); err != nil {
		return err
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// encoding/json silently replaces orphaned surrogate escapes with U+FFFD.
// Only inspect an already valid JSON stream and skip literal backslashes.
func pairedSurrogates(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) || raw[i] != 'u' {
			continue
		}
		if i+5 > len(raw) {
			return false
		}
		first, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if first < 0xd800 || first > 0xdfff {
			continue
		}
		if first >= 0xdc00 || i+7 > len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		second, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if second < 0xdc00 || second > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

type frame struct {
	id    string
	board diagram
	raw   []byte
}

type drawingView struct {
	selected     string
	version      uint64
	sceneVersion uint64
}

type drawing struct {
	req      gp.OpenRequest
	frames   []frame
	cursor   int
	revision uint64
	views    map[string]*drawingView
}

func newDrawing(req gp.OpenRequest, src gp.Snapshot) (gp.Session, gp.State, error) {
	if src == nil || req.Source == nil || req.Source.Kind != "bytes" || !strings.HasSuffix(strings.ToLower(req.Source.Name), ".drawing") || src.Size() < 0 || src.Size() > maxDrawingBytes {
		return nil, gp.State{}, problem("请选择 256 KiB 以内的 .drawing 文件")
	}
	raw := make([]byte, int(src.Size()))
	if len(raw) > 0 {
		if _, err := src.ReadAt(raw, 0); err != nil {
			return nil, gp.State{}, err
		}
	}
	d := diagram{Version: 1, Title: "新画布", Nodes: []node{}, Edges: []edge{}}
	if len(raw) > 0 {
		d = diagram{}
		if err := strictJSON(raw, &d); err != nil {
			return nil, gp.State{}, problem("画布含无效或无法保留的数据，已取消打开")
		}
		if err := d.validate(); err != nil {
			return nil, gp.State{}, err
		}
	}
	s := &drawing{req: req, frames: []frame{{id: "initial", board: d, raw: raw}}, views: make(map[string]*drawingView)}
	return s, s.state(), nil
}

func (s *drawing) state() gp.State {
	return gp.State{Revision: s.revision, StateID: s.frames[s.cursor].id, CanUndo: s.cursor > 0, CanRedo: s.cursor+1 < len(s.frames)}
}

func (s *drawing) Serialize(ctx context.Context, revision uint64, w io.Writer) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.req.Mode != "edit" || revision != s.revision {
		return problem("画布只读或版本已变化")
	}
	_, err := w.Write(s.frames[s.cursor].raw)
	return err
}

func (s *drawing) Close(context.Context) error { s.frames = nil; s.views = nil; return nil }
func (s *drawing) Detach(_ context.Context, req gp.DetachRequest) error {
	delete(s.views, req.ViewID)
	return nil
}

func (d diagram) find(id string) int {
	return slices.IndexFunc(d.Nodes, func(n node) bool { return n.ID == id })
}

type operation struct {
	Op    string `json:"op"`
	ID    string `json:"id,omitempty"`
	Label string `json:"label,omitempty"`
	Kind  string `json:"kind,omitempty"`
	To    string `json:"to,omitempty"`
	X     *int   `json:"x,omitempty"`
	Y     *int   `json:"y,omitempty"`
}

func (d *diagram) apply(o operation) error {
	idx := d.find(o.ID)
	if idx < 0 && o.Op != "add" && o.Op != "title" {
		return problem("节点不存在")
	}
	switch o.Op {
	case "title":
		d.Title = o.Label
	case "rename":
		d.Nodes[idx].Label = o.Label
	case "kind":
		d.Nodes[idx].Kind = o.Kind
	case "move":
		if o.X == nil || o.Y == nil {
			return problem("缺少节点坐标")
		}
		d.Nodes[idx].X, d.Nodes[idx].Y = *o.X, *o.Y
	case "add":
		n := 1
		for d.find(fmt.Sprintf("n%d", n)) >= 0 {
			n++
		}
		x, y := 60+len(d.Nodes)%4*212, 60+len(d.Nodes)/4*115
		if o.X != nil && o.Y != nil {
			x, y = *o.X, *o.Y
		}
		if o.Kind == "" {
			o.Kind = "step"
		}
		if o.Label == "" {
			o.Label = "新步骤 " + strconv.Itoa(n)
		}
		d.Nodes = append(d.Nodes, node{fmt.Sprintf("n%d", n), o.Label, o.Kind, x, y})
	case "delete":
		d.Nodes = slices.Delete(d.Nodes, idx, idx+1)
		d.Edges = slices.DeleteFunc(d.Edges, func(e edge) bool { return e.From == o.ID || e.To == o.ID })
	case "connect":
		d.Edges = append(d.Edges, edge{o.ID, o.To, o.Label})
	case "disconnect":
		found := slices.IndexFunc(d.Edges, func(e edge) bool { return e.From == o.ID && e.To == o.To })
		if found < 0 {
			return problem("连接不存在")
		}
		d.Edges = slices.Delete(d.Edges, found, found+1)
	default:
		return problem("画布操作不受支持")
	}
	return d.validate()
}

func (s *drawing) Event(ctx context.Context, r gp.EventRequest) (gp.EventResult, error) {
	v := s.views[r.ViewID]
	if v == nil || r.SessionID != s.req.SessionID || r.BaseRevision != s.revision || r.ViewVersion != v.version {
		return gp.EventResult{}, problem("画布状态已过期")
	}
	if ctx.Err() != nil {
		return gp.EventResult{}, ctx.Err()
	}
	current := s.frames[s.cursor].board
	result := func(refresh string) gp.EventResult {
		return gp.EventResult{OpID: r.OpID, State: s.state(), ViewVersion: v.version, Refresh: refresh}
	}
	if r.Type == "select" && r.NodeID == "shapes" && s.req.Renderer == "native" {
		var payload struct {
			ID string `json:"id"`
		}
		if strictJSON(r.Payload, &payload) != nil || current.find(payload.ID) < 0 {
			return gp.EventResult{}, problem("选择的节点已失效")
		}
		v.selected = payload.ID
		v.version++
		v.sceneVersion++
		return result("view"), nil
	}
	if r.Type == "canvas.click" && r.NodeID == "board" && s.req.Renderer == "native" {
		var payload gp.CanvasClickPayload
		if json.Unmarshal(r.Payload, &payload) != nil {
			return gp.EventResult{}, problem("无效的画布点击数据")
		}
		if payload.SceneVersion != v.sceneVersion {
			return gp.EventResult{}, &gp.RPCError{Code: gp.CodeStale, Message: "画布场景已过期"}
		}
		if payload.HitID == "" || current.find(payload.HitID) < 0 || v.selected == payload.HitID {
			return result("none"), nil
		}
		v.selected = payload.HitID
		v.version++
		v.sceneVersion++
		return result("view"), nil
	}
	if s.req.Mode != "edit" {
		return gp.EventResult{}, problem("画布只读")
	}
	switch r.Type {
	case "undo":
		if s.cursor == 0 {
			return gp.EventResult{}, problem("没有可撤销的操作")
		}
		s.cursor--
	case "redo":
		if s.cursor+1 == len(s.frames) {
			return gp.EventResult{}, problem("没有可重做的操作")
		}
		s.cursor++
	default:
		var op operation
		if s.req.Renderer == "webview" {
			if r.NodeID != "page" || r.Type != "message" || strictJSON(r.Payload, &op) != nil {
				return gp.EventResult{}, problem("无效的页面操作")
			}
		} else {
			var err error
			op, err = current.nativeOperation(v, r)
			if err != nil {
				return gp.EventResult{}, err
			}
		}
		board := current
		board.Nodes = slices.Clone(current.Nodes)
		board.Edges = slices.Clone(current.Edges)
		if err := board.apply(op); err != nil {
			return gp.EventResult{}, err
		}
		if board.Title == current.Title && slices.Equal(board.Nodes, current.Nodes) && slices.Equal(board.Edges, current.Edges) {
			if r.Type == "canvas.dragEnd" && op.ID != "" && v.selected != op.ID {
				v.selected = op.ID
				v.version++
				v.sceneVersion++
				return result("view"), nil
			}
			return result("none"), nil
		}
		raw, err := json.MarshalIndent(board, "", "  ")
		if err != nil || len(raw)+1 > maxDrawingBytes {
			return gp.EventResult{}, problem("操作后画布超过 256 KiB")
		}
		if ctx.Err() != nil {
			return gp.EventResult{}, ctx.Err()
		}
		clear(s.frames[s.cursor+1:])
		s.frames = append(s.frames[:s.cursor+1], frame{id: fmt.Sprintf("rev%d", s.revision+1), board: board, raw: append(raw, '\n')})
		if len(s.frames) > 64 {
			s.frames[0] = frame{}
			s.frames = s.frames[1:]
		}
		s.cursor = len(s.frames) - 1
		if op.Op == "add" {
			v.selected = board.Nodes[len(board.Nodes)-1].ID
		} else if r.Type == "canvas.dragEnd" && op.ID != "" {
			v.selected = op.ID
		}
	}
	s.revision++
	for _, view := range s.views {
		view.version++
		view.sceneVersion++
	}
	return result("view"), nil
}

const (
	canvasNodeW = 164
	canvasNodeH = 56
)

func (s *drawing) hasCanvasCap() bool {
	return s.req.Renderer == "native" && slices.Contains(s.req.EffectiveRenderCapabilities(), gp.CapabilityCanvas)
}

func (s *drawing) Canvas(ctx context.Context, req gp.CanvasRequest) (gp.CanvasScene, error) {
	if ctx.Err() != nil {
		return gp.CanvasScene{}, ctx.Err()
	}
	v := s.views[req.ViewID]
	if v == nil || req.SessionID != s.req.SessionID || req.Revision != s.revision || req.ViewVersion != v.version || req.SceneVersion != v.sceneVersion {
		return gp.CanvasScene{}, &gp.RPCError{Code: gp.CodeStale, Message: "画布场景已过期"}
	}
	d := s.frames[s.cursor].board
	b := gp.NewCanvasBuilder()
	nodePos := make(map[string]node, len(d.Nodes))
	for _, n := range d.Nodes {
		nodePos[n.ID] = n
	}

	// Draw directed edges first so nodes sit cleanly on top.
	for _, e := range d.Edges {
		from, ok1 := nodePos[e.From]
		to, ok2 := nodePos[e.To]
		if !ok1 || !ok2 {
			continue
		}
		x0, y0, x1, y1, ok := clipEdgeEndpoints(from, to)
		if !ok {
			continue
		}
		b.Line(x0, y0, x1, y1, "theme:textMuted", 1.75, false, true)
		if e.Label != "" {
			const edgeLabelW = 140
			mx, my := (x0+x1)/2-edgeLabelW/2, (y0+y1)/2-14
			b.Text(mx, my, e.Label, 11, edgeLabelW, false, "center", "theme:textMuted")
		}
	}

	draggable := s.req.Mode == "edit"
	cursor := "pointer"
	if draggable {
		cursor = "move"
	}
	for _, n := range d.Nodes {
		x, y := float32(n.X), float32(n.Y)
		selected := n.ID == v.selected
		fill := "theme:surface"
		stroke := "theme:border"
		sw := float32(1.5)
		if selected {
			fill = "theme:selection"
			stroke = "theme:accent"
			sw = 2.5
		}
		switch n.Kind {
		case "start":
			if !selected {
				stroke = "theme:success"
			}
			b.Rect(x, y, canvasNodeW, canvasNodeH, 24, fill, stroke, sw, false)
		case "end":
			if !selected {
				stroke = "theme:accent"
			}
			b.Rect(x, y, canvasNodeW, canvasNodeH, 24, fill, stroke, sw, false)
		case "decision":
			if !selected {
				stroke = "theme:warning"
			}
			cx, cy := x+canvasNodeW/2, y+canvasNodeH/2
			b.Path([]gp.PathSeg{
				{Op: "M", Args: []float32{cx, y - 4}},
				{Op: "L", Args: []float32{x + canvasNodeW + 4, cy}},
				{Op: "L", Args: []float32{cx, y + canvasNodeH + 4}},
				{Op: "L", Args: []float32{x - 4, cy}},
				{Op: "Z"},
			}, fill, stroke, sw)
		case "note":
			b.Rect(x, y, canvasNodeW, canvasNodeH, 6, fill, stroke, sw, true)
		default:
			b.Rect(x, y, canvasNodeW, canvasNodeH, 8, fill, stroke, sw, false)
		}
		b.ClipPush(x+6, y+4, canvasNodeW-12, canvasNodeH-8, 4)
		b.Text(x+8, y+18, n.Label, 12.5, canvasNodeW-16, selected, "center", "theme:text")
		b.ClipPop()
		tip := truncateUTF8Bytes(fmt.Sprintf("%s (%s)", n.Label, n.Kind), 256)
		b.HitBox(n.ID, x, y, canvasNodeW, canvasNodeH, cursor, "theme:accent", tip, draggable)
	}

	ops, hits := b.Build()
	return gp.CanvasScene{
		SessionID:    req.SessionID,
		ViewID:       req.ViewID,
		NodeID:       req.NodeID,
		Revision:     req.Revision,
		ViewVersion:  req.ViewVersion,
		SceneVersion: req.SceneVersion,
		Ops:          ops,
		HitRegions:   hits,
	}, nil
}

// clipEdgeEndpoints intersects the center-to-center ray with both source and
// target shape boundaries so arrowheads land directly on the node perimeter (M7).
func clipEdgeEndpoints(from, to node) (x0, y0, x1, y1 float32, ok bool) {
	cx0, cy0 := float32(from.X)+canvasNodeW/2, float32(from.Y)+canvasNodeH/2
	cx1, cy1 := float32(to.X)+canvasNodeW/2, float32(to.Y)+canvasNodeH/2
	dx, dy := cx1-cx0, cy1-cy0
	if dx == 0 && dy == 0 {
		return 0, 0, 0, 0, false
	}
	tStart := rayExitDistance(from.Kind, dx, dy)
	tEnd := rayExitDistance(to.Kind, -dx, -dy)
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if tStart+tEnd >= dist-4 {
		return cx0, cy0, cx1, cy1, true
	}
	ux, uy := dx/dist, dy/dist
	return cx0 + ux*tStart, cy0 + uy*tStart, cx1 - ux*tEnd, cy1 - uy*tEnd, true
}

func rayExitDistance(kind string, dx, dy float32) float32 {
	hw := float32(canvasNodeW)/2 + 2
	hh := float32(canvasNodeH)/2 + 2
	adx := float32(math.Abs(float64(dx)))
	ady := float32(math.Abs(float64(dy)))
	dist := float32(math.Hypot(float64(adx), float64(ady)))
	if dist == 0 {
		return 0
	}
	if kind == "decision" {
		// Diamond boundary: |x|/(hw+4) + |y|/(hh+4) = 1
		dw, dh := hw+4, hh+4
		denom := adx/dw + ady/dh
		if denom <= 0 {
			return 0
		}
		return dist / denom
	}
	// Axis-aligned box boundary: max(|x|/hw, |y|/hh) = 1
	scale := max(adx/hw, ady/hh)
	if scale <= 0 {
		return 0
	}
	return dist / scale
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const ell = "…"
	limit := maxBytes - len(ell)
	if limit <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if i > limit {
			break
		}
		n = i
	}
	return s[:n] + ell
}
