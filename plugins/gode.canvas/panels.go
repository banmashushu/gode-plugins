package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type panel struct {
	parent       *plugin
	id, kind     string
	version      uint64
	caps         []string
	root, dir    string
	listing      *gp.WorkspaceList
	pending      gp.Effect
	message      string
	onlyDrawings bool
}

func (p *plugin) panel(req gp.OpenRequest) (gp.Session, gp.State, error) {
	if req.ProviderID != "guide" && req.ProviderID != "library" && req.ProviderID != "activity" {
		return nil, gp.State{}, problem("面板不存在")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.observers == nil {
		p.observers = map[string]string{}
	}
	p.observers[req.SessionID] = req.ProviderID
	return &panel{parent: p, id: req.SessionID, kind: req.ProviderID, version: 1, caps: slices.Clone(p.caps)}, gp.State{StateID: "panel"}, nil
}

func (s *panel) Close(context.Context) error {
	s.parent.mu.Lock()
	defer s.parent.mu.Unlock()
	delete(s.parent.observers, s.id)
	return nil
}

func (p *plugin) SubscriptionsChanged(context.Context, gp.Subscriptions) {}
func (p *plugin) WorkspaceEvent(_ context.Context, e gp.WorkspaceEvent) {
	label := map[string]string{"document.saved": "画布已保存", "document.externalChange": "原件已在外部变化", "theme.changed": "窗口主题已切换", "locale.changed": "窗口语言已切换", "workspace.filesChanged": "项目目录有变化"}[e.Topic]
	if label == "" {
		return
	}
	p.mu.Lock()
	if e.Resync {
		label += " · 已重新同步"
	}
	p.activity = append([]string{fmt.Sprintf("%s   ·   #%d", label, e.Seq)}, p.activity...)
	if len(p.activity) > 30 {
		p.activity = p.activity[:30]
	}
	var ids []string
	for id, kind := range p.observers {
		if kind == "activity" {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	if p.server != nil {
		for _, id := range ids {
			_ = p.server.Invalidate(gp.Invalidation{SessionID: id, Refresh: "view"})
		}
	}
}

func (s *panel) View(_ context.Context, _ gp.ViewRequest) (gp.ViewResult, error) {
	var children []gp.Node
	switch s.kind {
	case "guide":
		children = []gp.Node{
			text("heading", "矢量画布 · 操作指南", "accent"),
			text("setup", "右键 .drawing 文件，选择「打开方式 → 矢量画布」。新建空白 .drawing 文件也可以开始绘制。", "default"),
			text("arrange", "1   拖动节点调整位置。选择节点后可以更改名称和类型。按方向键微移。", "default"),
			text("connect", "2   选中节点后点击「连线」，再选另一个节点。选中连线可以删除。点击空白处取消选中。", "default"),
			text("scale", "3   在空白处拖动画布，用缩放按钮调整比例。点击「适应」查看全图。", "default"),
			text("save", "4   用 Gode 工具栏撤销、重做和保存。每次拖动在松开时提交一次修改。", "default"),
			text("native", "原生模式可以选择节点，编辑名称、类型和坐标，添加或删除节点。仅图形模式提供拖动和连线。", "muted"),
			text("security", "项目列表只显示元数据。通过只读选择器打开文件时，Gode 仅向本插件交付你选中的画布。", "muted"),
		}
	case "activity":
		children = append(children, text("caption", "当前工作区 · 最近 30 条通知", "accent"))
		s.parent.mu.Lock()
		records := slices.Clone(s.parent.activity)
		s.parent.mu.Unlock()
		if len(records) == 0 {
			children = append(children, text("empty", "暂无事件。保存画布、切换主题或修改项目文件后，记录会出现在这里。", "muted"))
		}
		for i, record := range records {
			children = append(children, text(fmt.Sprintf("record%d", i), record, "default"))
		}
	case "library":
		children = s.library()
	}
	return gp.ViewResult{ViewVersion: s.version, Root: column("panel", children...)}, nil
}

func (s *panel) library() []gp.Node {
	items := []gp.Node{text("about", "浏览项目文件，选择画布可只读打开。", "muted")}
	if slices.Contains(s.caps, gp.CapabilityWorkspacePick) {
		items = append(items, button("pick", "只读打开画布…"))
	}
	if s.message != "" {
		items = append(items, text("notice", s.message, "accent"))
	}
	if slices.Contains(s.caps, gp.CapabilityStorage) {
		title := "仅显示画布"
		if s.onlyDrawings {
			title = "显示全部文件"
		}
		items = append(items, button("filter", title), button("load", "读取上次的筛选偏好"))
	}
	if !slices.Contains(s.caps, gp.CapabilityWorkspaceList) {
		return append(items, text("disabled", "没有浏览项目目录的授权。", "warning"))
	}
	items = append(items, button("roots", "工作区根目录"))
	if s.listing == nil {
		return items
	}
	if s.root != "" {
		items = append(items, text("current", "目录  /"+s.dir, "accent"), button("up", "上一级"))
	}
	count := 0
	for i, e := range s.listing.Entries {
		id := fmt.Sprintf("entry%d", i)
		if e.Kind == "file" {
			if s.onlyDrawings && !strings.HasSuffix(strings.ToLower(e.Name), ".drawing") {
				continue
			}
			items = append(items, text(id, fmt.Sprintf("%s   ·   %d B", e.Name, e.Size), "default"))
		} else {
			items = append(items, button(id, e.Name+"   ›"))
		}
		count++
	}
	if count == 0 {
		items = append(items, text("empty", "本页没有匹配的文件。", "muted"))
	}
	if s.listing.Next != "" {
		items = append(items, button("more", "下一页"))
	}
	return items
}

func (s *panel) Event(_ context.Context, e gp.EventRequest) (gp.EventResult, error) {
	if e.Type != "activate" || s.kind != "library" {
		return gp.EventResult{}, problem("操作不可用")
	}
	job := gp.Effect{Type: "workspace.list", ID: "list", Limit: 40}
	switch e.NodeID {
	case "filter":
		job = gp.Effect{ID: "filter", Type: "storage.set", Key: "onlyDrawings", Value: fmt.Sprint(!s.onlyDrawings)}
	case "load":
		job = gp.Effect{ID: "load", Type: "storage.get", Key: "onlyDrawings"}
	case "pick":
		job = gp.Effect{ID: "pick", Type: "workspace.pick", Mode: "read", Extensions: []string{".drawing"}}
	case "roots":
	case "more":
		if s.listing == nil || s.listing.Next == "" {
			return gp.EventResult{}, problem("没有下一页")
		}
		job.RootID, job.Path, job.Cursor = s.root, s.dir, s.listing.Next
	case "up":
		if s.dir != "" {
			job.RootID, job.Path = s.root, path.Dir(s.dir)
			if job.Path == "." {
				job.Path = ""
			}
		}
	default:
		ok := false
		if s.listing != nil {
			for i, entry := range s.listing.Entries {
				if e.NodeID != fmt.Sprintf("entry%d", i) {
					continue
				}
				switch entry.Kind {
				case "root":
					job.RootID = entry.ID
					ok = true
				case "directory":
					job.RootID, job.Path = s.root, path.Join(s.dir, entry.Name)
					ok = true
				}
			}
		}
		if !ok {
			return gp.EventResult{}, problem("目录已变化")
		}
	}
	if err := gp.ValidateEffects(e, []gp.Effect{job}, s.caps); err != nil {
		return gp.EventResult{}, err
	}
	s.pending = job
	return gp.EventResult{State: gp.State{StateID: "panel"}, Refresh: "none", Effects: &gp.EffectList{job}}, nil
}

func (s *panel) EffectResult(_ context.Context, r gp.EffectResult) error {
	job := s.pending
	if job.ID == "" || job.ID != r.EffectID {
		return problem("失效的目录查询")
	}
	s.pending = gp.Effect{}
	s.version++
	if r.Status != "ok" {
		s.message = map[string]string{"cancelled": "已取消", "denied": "未授权或文件不属于工作区", "failed": "请求失败，请重试"}[r.Status]
		return nil
	}
	s.message = ""
	switch job.ID {
	case "list":
		var list gp.WorkspaceList
		if json.Unmarshal(r.Result, &list) != nil {
			return problem("无法读取目录")
		}
		s.listing = &list
		s.root, s.dir = job.RootID, job.Path
	case "pick":
		s.message = "已交由 Gode 只读打开"
	case "filter":
		s.onlyDrawings = job.Value == "true"
		s.message = "筛选偏好已保存到当前工作区"
	case "load":
		var pref struct {
			Found bool
			Value string
		}
		if json.Unmarshal(r.Result, &pref) != nil {
			return problem("无法读取偏好")
		}
		s.onlyDrawings = pref.Found && pref.Value == "true"
		if pref.Found {
			s.message = "已读取筛选偏好"
		} else {
			s.message = "这里还没有保存的偏好"
		}
	}
	return nil
}
