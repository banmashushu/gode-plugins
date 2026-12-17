package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func text(id, label, tone string) gp.Node {
	return gp.Node{ID: id, Type: "text", Props: gp.NodeProps{Text: label, Tone: tone}}
}

func button(id, label string) gp.Node {
	return gp.Node{ID: id, Type: "button", Props: gp.NodeProps{Text: label}, Events: []string{"activate"}}
}

func input(id, label, value string, ro bool) gp.Node {
	n := gp.Node{ID: id, Type: "input", Props: gp.NodeProps{Label: label, Value: value, ReadOnly: ro}}
	if !ro {
		n.Events = []string{"change"}
	}
	return n
}

func column(id string, items ...gp.Node) *gp.Node {
	return &gp.Node{ID: id, Type: "column", Props: gp.NodeProps{Padding: 12, Gap: 10}, Children: items}
}

func (s *drawing) View(ctx context.Context, r gp.ViewRequest) (gp.ViewResult, error) {
	if r.Revision != s.revision || r.SessionID != s.req.SessionID {
		return gp.ViewResult{}, problem("画布已更新")
	}
	v := s.views[r.ViewID]
	if v == nil {
		v = &drawingView{version: 1, sceneVersion: 1}
		s.views[r.ViewID] = v
	}
	d := s.frames[s.cursor].board
	out := gp.ViewResult{Revision: s.revision, ViewVersion: v.version}
	if s.req.Renderer == "webview" {
		data, err := json.Marshal(d)
		if err != nil {
			return gp.ViewResult{}, err
		}
		out.Root = &gp.Node{Type: "webview", ID: "page", Props: gp.NodeProps{Data: data}}
		if s.req.Mode == "edit" {
			out.Root.Events = []string{"message"}
		}
	} else {
		out.Root = d.nativeView(v, s.req.Mode == "read", s.hasCanvasCap())
	}
	return out, ctx.Err()
}

func (d diagram) nativeView(v *drawingView, ro, withCanvas bool) *gp.Node {
	heading := fmt.Sprintf("原生节点编辑器 · %d 个节点，%d 条连线", len(d.Nodes), len(d.Edges))
	if withCanvas {
		heading = fmt.Sprintf("原生矢量画布 · %d 个节点，%d 条连线（支持拖拽与滚轮缩放）", len(d.Nodes), len(d.Edges))
	}
	root := column("drawing", text("heading", heading, "accent"))
	if withCanvas {
		worldW, worldH := float32(1200), float32(720)
		for _, n := range d.Nodes {
			if fw := float32(n.X) + canvasNodeW + 120; fw > worldW {
				worldW = fw
			}
			if fh := float32(n.Y) + canvasNodeH + 120; fh > worldH {
				worldH = fh
			}
		}
		if worldW > gp.MaxCanvasWorld {
			worldW = gp.MaxCanvasWorld
		}
		if worldH > gp.MaxCanvasWorld {
			worldH = gp.MaxCanvasWorld
		}
		events := []string{"canvas.click"}
		if !ro {
			events = append(events, "canvas.dragEnd")
		}
		root.Children = append(root.Children, gp.Node{
			ID:     "board",
			Type:   "canvas",
			Events: events,
			Props: gp.NodeProps{
				Grow:     1,
				ReadOnly: ro,
				Canvas: &gp.CanvasProps{
					Label:        d.Title,
					WorldWidth:   worldW,
					WorldHeight:  worldH,
					MinZoom:      0.25,
					MaxZoom:      4.0,
					GridStyle:    "dots",
					GridSpacing:  24,
					PanZoom:      true,
					Interactive:  true,
					SceneVersion: v.sceneVersion,
				},
			},
		})
	}
	root.Children = append(root.Children, input("title", "画布名称", d.Title, ro))
	if len(d.Nodes) > 0 {
		i := d.find(v.selected)
		if i < 0 {
			i = 0
			v.selected = d.Nodes[i].ID
		}
		tabs := gp.Node{ID: "shapes", Type: "tabs", Events: []string{"select"}, Props: gp.NodeProps{Label: "节点", Selected: v.selected}}
		for _, n := range d.Nodes {
			tabs.Props.Items = append(tabs.Props.Items, gp.Option{ID: n.ID, Title: n.Label})
		}
		n := d.Nodes[i]
		category := gp.Node{ID: "kind", Type: "select", Props: gp.NodeProps{Label: "类型", Value: n.Kind, Options: kinds, ReadOnly: ro}}
		if !ro {
			category.Events = []string{"change"}
		}
		root.Children = append(root.Children, tabs, input("label", "节点名称", n.Label, ro), category,
			gp.Node{Type: "row", ID: "position", Props: gp.NodeProps{Gap: 10}, Children: []gp.Node{
				input("x", "横坐标", strconv.Itoa(n.X), ro), input("y", "纵坐标", strconv.Itoa(n.Y), ro),
			}})
		for j, link := range d.Edges {
			if link.From == n.ID || link.To == n.ID {
				from := d.Nodes[d.find(link.From)].Label
				to := d.Nodes[d.find(link.To)].Label
				label := from + " → " + to
				if link.Label != "" {
					label += " · " + link.Label
				}
				root.Children = append(root.Children, text(fmt.Sprintf("link%d", j), label, "muted"))
			}
		}
	} else {
		root.Children = append(root.Children, text("empty", "画布还没有节点。", "muted"))
	}
	if !ro {
		row := gp.Node{Type: "row", ID: "commands", Props: gp.NodeProps{Gap: 10}, Children: []gp.Node{button("add", "添加节点")}}
		if len(d.Nodes) > 0 {
			row.Children = append(row.Children, button("delete", "删除所选节点"))
		}
		root.Children = append(root.Children, row)
	}
	return root
}

func (d diagram) nativeOperation(v *drawingView, r gp.EventRequest) (operation, error) {
	if r.Type == "canvas.dragEnd" && r.NodeID == "board" {
		var p gp.CanvasDragPayload
		if json.Unmarshal(r.Payload, &p) != nil {
			return operation{}, problem("无效的画布拖拽数据")
		}
		if p.SceneVersion != v.sceneVersion {
			return operation{}, &gp.RPCError{Code: gp.CodeStale, Message: "画布场景已过期"}
		}
		i := d.find(p.HitID)
		if i < 0 {
			return operation{}, problem("拖拽的节点不存在")
		}
		nx := d.Nodes[i].X + int(p.X-p.StartX)
		ny := d.Nodes[i].Y + int(p.Y-p.StartY)
		if nx < 0 {
			nx = 0
		} else if nx > maxCoordinate {
			nx = maxCoordinate
		}
		if ny < 0 {
			ny = 0
		} else if ny > maxCoordinate {
			ny = maxCoordinate
		}
		return operation{Op: "move", ID: p.HitID, X: &nx, Y: &ny}, nil
	}
	if r.Type == "activate" && (r.NodeID == "add" || r.NodeID == "delete") {
		return operation{Op: r.NodeID, ID: v.selected}, nil
	}
	var field struct {
		Value string `json:"value"`
	}
	if r.Type != "change" || strictJSON(r.Payload, &field) != nil {
		return operation{}, problem("无效的字段修改")
	}
	op := operation{ID: v.selected}
	switch r.NodeID {
	case "title":
		op.Op, op.Label = "title", field.Value
	case "label":
		op.Op, op.Label = "rename", field.Value
	case "kind":
		op.Op, op.Kind = "kind", field.Value
	case "x", "y":
		i := d.find(v.selected)
		n, err := strconv.Atoi(field.Value)
		if err != nil || i < 0 {
			return operation{}, problem("请输入有效的整数坐标")
		}
		x, y := d.Nodes[i].X, d.Nodes[i].Y
		if r.NodeID == "x" {
			x = n
		} else {
			y = n
		}
		op.Op, op.X, op.Y = "move", &x, &y
	default:
		return operation{}, problem("字段不可编辑")
	}
	return op, nil
}
