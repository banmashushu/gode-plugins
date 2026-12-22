package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const workloadPanelID = "workload_panel"

type workloadPanelSession struct {
	plugin     *AtlassianPlugin
	id         string
	hasWidgets bool
	hasCanvas  bool
	openedAt   time.Time

	mu            sync.Mutex
	closed        bool
	sessionCtx    context.Context
	sessionCancel context.CancelFunc
	loadCancel    context.CancelFunc
	stateSeq      uint64
	renderedSeq   uint64
	loadSeq       uint64
	sceneVersion  uint64
	loading       bool
	loadingLabel  string
	retryTimer    *time.Timer
	viewVersions  map[string]uint64
	viewDirty     map[string]bool
	period        string // "day" | "week" | "month"
	anchorDate    string // YYYY-MM-DD
	viewMode      string // "gantt" | "cards"
	data          *workload
	errMsg        string
	notice        string
}

func normalizeWorkloadTarget(period, date string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "day", "week", "month":
		period = strings.ToLower(strings.TrimSpace(period))
	default:
		period = "week"
	}
	date = strings.TrimSpace(date)
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		date = time.Now().Format(time.DateOnly)
	}
	return period, date
}

func (p *AtlassianPlugin) setWorkloadTarget(ctx context.Context, period, date string) {
	period, date = normalizeWorkloadTarget(period, date)
	p.workspaceMu.Lock()
	p.workloadTargetPeriod = period
	p.workloadTargetDate = date
	sessions := make([]*workloadPanelSession, 0, len(p.workloadSessions))
	for _, s := range p.workloadSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	for _, s := range sessions {
		s.mu.Lock()
		same := workloadMatchesTarget(s.data, period, date)
		s.period = period
		s.anchorDate = date
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		if same {
			s.invalidateHost()
			continue
		}
		s.reloadWorkload(ctx, false, true)
	}
}

func (p *AtlassianPlugin) resetWorkloadSessions(ctx context.Context) {
	p.workspaceMu.Lock()
	sessions := make([]*workloadPanelSession, 0, len(p.workloadSessions))
	for _, s := range p.workloadSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	for _, s := range sessions {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			continue
		}
		s.loadSeq++
		cancel := s.loadCancel
		s.loadCancel = nil
		s.data = nil
		s.sceneVersion++
		s.errMsg = ""
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		s.reloadWorkload(ctx, true, true)
	}
}

func (p *AtlassianPlugin) openWorkloadPanel(ctx context.Context, req godeplugin.OpenRequest) (godeplugin.Session, godeplugin.State, error) {
	caps := req.EffectiveRenderCapabilities()
	hasWidgets := slices.Contains(caps, godeplugin.CapabilityWidgets)
	if !hasWidgets {
		return nil, godeplugin.State{}, &godeplugin.RPCError{Code: godeplugin.CodeUnsupported, Message: "当前宿主不支持原生工时与排期看板（需要 ui.widgets/1）"}
	}
	hasCanvas := slices.Contains(caps, godeplugin.CapabilityCanvas)
	initialMode := "cards"
	if hasCanvas {
		initialMode = "gantt"
	}
	p.workspaceMu.Lock()
	period, date := normalizeWorkloadTarget(p.workloadTargetPeriod, p.workloadTargetDate)
	p.workspaceMu.Unlock()

	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &workloadPanelSession{
		plugin:        p,
		id:            req.SessionID,
		hasWidgets:    hasWidgets,
		hasCanvas:     hasCanvas,
		openedAt:      time.Now(),
		sessionCtx:    sessCtx,
		sessionCancel: sessCancel,
		sceneVersion:  1,
		viewVersions:  map[string]uint64{},
		viewDirty:     map[string]bool{},
		period:        period,
		anchorDate:    date,
		viewMode:      initialMode,
	}

	needFetch := true
	if cl, _, _ := p.getClient(); cl != nil && cl.Configured() {
		if cached, ok := cl.jiraCache.getWorkload(period, date, time.Now()); ok {
			s.data = cached
			needFetch = false
		}
	}

	p.workspaceMu.Lock()
	if p.workloadSessions == nil {
		p.workloadSessions = map[string]*workloadPanelSession{}
	}
	p.workloadSessions[s.id] = s
	p.workspaceMu.Unlock()

	if needFetch {
		s.reloadWorkload(ctx, false, true)
	}
	return s, godeplugin.State{StateID: "panel"}, nil
}

func (s *workloadPanelSession) markViewsDirtyLocked() {
	s.stateSeq++
	for vid := range s.viewVersions {
		s.viewDirty[vid] = true
	}
}

func (s *workloadPanelSession) sendHostInvalidate() {
	s.plugin.mu.RLock()
	srv := s.plugin.server
	hasEv := s.plugin.hasEvents
	s.plugin.mu.RUnlock()
	if srv != nil && hasEv {
		_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Revision: 0, Refresh: "view"})
	}
}

func (s *workloadPanelSession) invalidateHost() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	hasRendered := len(s.viewVersions) > 0
	nearStartup := !s.openedAt.IsZero() && time.Since(s.openedAt) < 800*time.Millisecond
	if (!hasRendered || nearStartup) && s.retryTimer == nil && s.plugin.eventsEnabled() {
		s.retryTimer = time.AfterFunc(160*time.Millisecond, s.retryInvalidateIfPending)
	}
	s.mu.Unlock()
	if hasRendered {
		s.sendHostInvalidate()
	}
}

func (s *workloadPanelSession) retryInvalidateIfPending() {
	s.mu.Lock()
	s.retryTimer = nil
	if s.closed {
		s.mu.Unlock()
		return
	}
	hasRendered := len(s.viewVersions) > 0
	pending := s.renderedSeq < s.stateSeq
	if !hasRendered && pending && !s.openedAt.IsZero() && time.Since(s.openedAt) < 3*time.Second {
		s.retryTimer = time.AfterFunc(180*time.Millisecond, s.retryInvalidateIfPending)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if hasRendered && pending {
		s.sendHostInvalidate()
	}
}

func (s *workloadPanelSession) Close(context.Context) error {
	s.mu.Lock()
	s.closed = true
	cancel := s.sessionCancel
	s.sessionCancel = nil
	loadCancel := s.loadCancel
	s.loadCancel = nil
	if s.retryTimer != nil {
		s.retryTimer.Stop()
		s.retryTimer = nil
	}
	s.mu.Unlock()
	if loadCancel != nil {
		loadCancel()
	}
	if cancel != nil {
		cancel()
	}
	s.plugin.workspaceMu.Lock()
	delete(s.plugin.workloadSessions, s.id)
	s.plugin.workspaceMu.Unlock()
	return nil
}

func (s *workloadPanelSession) Detach(_ context.Context, req godeplugin.DetachRequest) error {
	s.mu.Lock()
	delete(s.viewVersions, req.ViewID)
	delete(s.viewDirty, req.ViewID)
	s.mu.Unlock()
	return nil
}

func (s *workloadPanelSession) EffectResult(_ context.Context, res godeplugin.EffectResult) error {
	if res.Status == "denied" {
		s.mu.Lock()
		s.errMsg = "该操作已被宿主拒绝或当前权限不足"
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
	} else if res.Status == "failed" {
		s.mu.Lock()
		s.errMsg = "跳转工单工作台失败，请重试"
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
	}
	return nil
}

func (s *workloadPanelSession) reloadWorkload(ctx context.Context, force, notifyNow bool) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		s.loadSeq++
		prevCancel := s.loadCancel
		s.loadCancel = nil
		s.data = nil
		s.sceneVersion++
		s.errMsg = "请先在左侧 Atlassian 侧边栏或插件设置中完成登录"
		s.loading = false
		s.loadingLabel = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		if prevCancel != nil {
			prevCancel()
		}
		if notifyNow {
			s.invalidateHost()
		}
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	period, anchor := s.period, s.anchorDate
	if !force {
		if cached, ok := cl.jiraCache.getWorkload(period, anchor, time.Now()); ok {
			s.loadSeq++
			prevCancel := s.loadCancel
			s.loadCancel = nil
			s.data = cached
			s.sceneVersion++
			s.loading = false
			s.loadingLabel = ""
			s.errMsg = ""
			s.markViewsDirtyLocked()
			s.mu.Unlock()
			if prevCancel != nil {
				prevCancel()
			}
			if notifyNow {
				s.invalidateHost()
			}
			return
		}
	}
	s.loadSeq++
	seq := s.loadSeq
	prevCancel := s.loadCancel
	s.loadCancel = nil
	if !workloadMatchesTarget(s.data, period, anchor) {
		s.data = nil
		s.sceneVersion++
	}
	s.loading = true
	s.loadingLabel = "正在加载排期与工时…"
	s.errMsg = ""
	baseCtx := s.sessionCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	async := s.plugin.eventsEnabled()
	var bgCtx context.Context
	var bgCancel context.CancelFunc
	if async {
		bgCtx, bgCancel = context.WithTimeout(baseCtx, 25*time.Second)
		s.loadCancel = bgCancel
	}
	s.markViewsDirtyLocked()
	s.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}

	run := func(runCtx context.Context) bool {
		w, err := s.plugin.loadWorkload(runCtx, cl, period, anchor)
		s.mu.Lock()
		if s.closed || s.loadSeq != seq {
			s.mu.Unlock()
			return false
		}
		s.loadCancel = nil
		s.loading = false
		s.loadingLabel = ""
		if err != nil {
			s.errMsg = err.Error()
		} else {
			s.data = w
			s.sceneVersion++
			s.errMsg = ""
			cl.jiraCache.putWorkload(period, anchor, w, time.Now())
		}
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true
	}

	if !async {
		run(ctx)
		return
	}
	if notifyNow {
		s.invalidateHost()
	}
	go func() {
		defer bgCancel()
		if run(bgCtx) {
			s.invalidateHost()
		}
	}()
}

func (s *workloadPanelSession) Canvas(ctx context.Context, req godeplugin.CanvasRequest) (godeplugin.CanvasScene, error) {
	if ctx.Err() != nil {
		return godeplugin.CanvasScene{}, ctx.Err()
	}
	if !s.hasCanvas || req.NodeID != ganttCanvasID {
		return godeplugin.CanvasScene{}, &godeplugin.RPCError{Code: godeplugin.CodeUnsupported, Message: "不支持的画布节点"}
	}
	s.mu.Lock()
	period := s.period
	anchor := s.anchorDate
	w := s.data
	s.mu.Unlock()
	if !workloadMatchesTarget(w, period, anchor) {
		w = nil
	}
	return buildWorkloadGanttScene(w, req), nil
}

func (s *workloadPanelSession) View(ctx context.Context, req godeplugin.ViewRequest) (godeplugin.ViewResult, error) {
	if ctx.Err() != nil {
		return godeplugin.ViewResult{}, ctx.Err()
	}
	cl, _, _ := s.plugin.getClient()
	configured := cl != nil && cl.Configured()

	s.mu.Lock()
	snapSeq := s.stateSeq
	period := s.period
	anchor := s.anchorDate
	viewMode := s.viewMode
	sceneVer := s.sceneVersion
	if sceneVer == 0 {
		sceneVer = 1
	}
	w := s.data
	loading := s.loading
	loadingLabel := s.loadingLabel
	errMsg := s.errMsg
	notice := s.notice
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		ver = 1
		delete(s.viewDirty, req.ViewID)
	} else if s.viewDirty[req.ViewID] {
		ver++
		delete(s.viewDirty, req.ViewID)
	}
	s.viewVersions[req.ViewID] = ver
	if snapSeq > s.renderedSeq {
		s.renderedSeq = snapSeq
	}
	s.mu.Unlock()

	root := s.renderView(configured, period, anchor, viewMode, sceneVer, w, loading, loadingLabel, errMsg, notice)
	return godeplugin.ViewResult{
		ViewVersion: ver,
		Root:        root,
	}, nil
}

func (s *workloadPanelSession) renderView(configured bool, period, anchor, viewMode string, sceneVer uint64, w *workload, loading bool, loadingLabel, errMsg, notice string) *godeplugin.Node {
	if !configured {
		return &godeplugin.Node{
			ID:    "wl_root",
			Type:  "column",
			Props: godeplugin.NodeProps{Padding: 14, Gap: 10},
			Children: []godeplugin.Node{
				{
					ID:    "wl_unconfigured",
					Type:  "card",
					Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "尚未登录 Atlassian Cloud", Subtitle: "登录后即可查看我的工时负荷、每日排期分布与任务明细"}},
					Children: []godeplugin.Node{
						{ID: "wl_unconf_msg", Type: "text", Props: godeplugin.NodeProps{Text: "请先在左侧 Atlassian 侧边栏或插件设置中完成 OAuth 2.0 / API Token 登录。", Tone: "warning"}},
						{ID: "wl_refresh", Type: "button", Props: godeplugin.NodeProps{Text: "重新检查连接"}, Events: []string{"activate"}},
					},
				},
			},
		}
	}

	children := make([]godeplugin.Node, 0, 10)
	periodTitle := formatWorkloadHeaderRange(period, anchor)
	unitLabel := map[string]string{"day": "天", "week": "周", "month": "月"}[period]
	if unitLabel == "" {
		unitLabel = "周"
	}

	children = append(children,
		godeplugin.Node{
			ID:    "wl_topbar",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "wl_range_badge", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(periodTitle, 64), Tone: "accent"}},
				{ID: "wl_prev", Type: "button", Props: godeplugin.NodeProps{Text: "上一" + unitLabel}, Events: []string{"activate"}},
				{ID: "wl_today", Type: "button", Props: godeplugin.NodeProps{Text: "回到今天"}, Events: []string{"activate"}},
				{ID: "wl_next", Type: "button", Props: godeplugin.NodeProps{Text: "下一" + unitLabel}, Events: []string{"activate"}},
				{ID: "wl_refresh", Type: "button", Props: godeplugin.NodeProps{Text: "↻ 刷新排期"}, Events: []string{"activate"}},
			},
		},
		godeplugin.Node{
			ID:   "wl_period",
			Type: "tabs",
			Props: godeplugin.NodeProps{
				Selected: period,
				Items: []godeplugin.Option{
					{ID: "day", Title: "今天"},
					{ID: "week", Title: "本周"},
					{ID: "month", Title: "本月"},
				},
			},
			Events: []string{"select"},
		},
	)

	if loadingNode := buildWorkspaceLoadingNode(loading, loadingLabel); loadingNode != nil {
		children = append(children, *loadingNode)
	}
	children = append(children, buildWorkspaceBannerNodes(errMsg, notice, "accent")...)

	if !workloadMatchesTarget(w, period, anchor) {
		w = nil
	}
	if w == nil {
		if loading {
			children = append(children, godeplugin.Node{
				ID:    "wl_loading_card",
				Type:  "card",
				Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "正在加载我的工时与排期…", Subtitle: "汇总当前周期内的 Jira 排期任务、每日负荷与待补全项"}},
			})
		}
		return &godeplugin.Node{
			ID:       "wl_root",
			Type:     "column",
			Props:    godeplugin.NodeProps{Padding: 14, Gap: 10},
			Children: children,
		}
	}

	summary := w.summary()
	var totalPlanned, totalCap float64
	workdayCount := 0
	for _, d := range w.Days {
		totalPlanned += d.Planned
		totalCap += d.Capacity
		if d.Capacity > 0 {
			workdayCount++
		}
	}
	loadPct := 0
	if totalCap > 0 {
		loadPct = int(math.Round(totalPlanned * 100 / totalCap))
	}
	balTone := "success"
	balDesc := fmt.Sprintf("负荷率 %d%%（健康）", loadPct)
	if totalCap == 0 {
		balTone = "muted"
		balDesc = "当前周期无可用工作日"
	} else if summary.balance.Tone == "error" {
		balTone = "error"
		balDesc = fmt.Sprintf("负荷率 %d%%（已超载）", loadPct)
	} else if loadPct >= 90 {
		balTone = "warning"
		balDesc = fmt.Sprintf("负荷率 %d%%（接近满载）", loadPct)
	}
	capSub := "休息日"
	if workdayCount > 0 {
		capSub = fmt.Sprintf("%d 个工作日", workdayCount)
	}
	pendingTone := "success"
	if len(w.Pending) > 0 {
		pendingTone = "warning"
	}

	// 1. KPI Summary Row (4 cards, matching prototype)
	children = append(children, godeplugin.Node{
		ID:    "wl_kpi_row",
		Type:  "row",
		Props: godeplugin.NodeProps{Gap: 10},
		Children: []godeplugin.Node{
			{
				ID:    "kpi_plan",
				Type:  "card",
				Props: godeplugin.NodeProps{Grow: 1, Card: &godeplugin.CardProps{Title: summary.plan.Label, Subtitle: fmt.Sprintf("%d 个活跃任务", len(w.Tasks))}},
				Children: []godeplugin.Node{
					{ID: "kpi_plan_val", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(summary.plan.Value, 64), Tone: "accent"}},
				},
			},
			{
				ID:    "kpi_cap",
				Type:  "card",
				Props: godeplugin.NodeProps{Grow: 1, Card: &godeplugin.CardProps{Title: "可用容量", Subtitle: capSub}},
				Children: []godeplugin.Node{
					{ID: "kpi_cap_val", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(summary.capacity.Value, 64), Tone: "muted"}},
				},
			},
			{
				ID:    "kpi_bal",
				Type:  "card",
				Props: godeplugin.NodeProps{Grow: 1, Card: &godeplugin.CardProps{Title: summary.balance.Label, Subtitle: truncateUTF8Bytes(balDesc, 512)}},
				Children: []godeplugin.Node{
					{ID: "kpi_bal_val", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(summary.balance.Value, 64), Tone: balTone}},
				},
			},
			{
				ID:    "kpi_pend",
				Type:  "card",
				Props: godeplugin.NodeProps{Grow: 1, Card: &godeplugin.CardProps{Title: "待补全项", Subtitle: fmt.Sprintf("超载天数 %s", summary.overload.Value)}},
				Children: []godeplugin.Node{
					{ID: "kpi_pend_val", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(fmt.Sprintf("%d 项", len(w.Pending)), 64), Tone: pendingTone}},
				},
			},
		},
	})

	// 2. Plan A View Switcher (甘特排期图 default when ui.canvas/1 is available / 每日负荷卡片)
	effectiveMode := viewMode
	if !s.hasCanvas || (effectiveMode != "gantt" && effectiveMode != "cards") {
		if s.hasCanvas {
			effectiveMode = "gantt"
		} else {
			effectiveMode = "cards"
		}
	}
	if s.hasCanvas {
		children = append(children, godeplugin.Node{
			ID:   "wl_view_mode",
			Type: "tabs",
			Props: godeplugin.NodeProps{
				Selected: effectiveMode,
				Items: []godeplugin.Option{
					{ID: "gantt", Title: "甘特排期图"},
					{ID: "cards", Title: "每日负荷卡片"},
				},
			},
			Events: []string{"select"},
		})
	}

	if effectiveMode == "gantt" {
		worldW, worldH := ganttWorldSize(w)
		children = append(children, godeplugin.Node{
			ID:   "wl_gantt_card",
			Type: "card",
			Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{
				Title:    "任务排期甘特图",
				Subtitle: "点击顶部日期（周一/周二…）下钻当日排期，点击任意甘特任务条跳转 Jira 工作台（月视图支持拖拽平移）",
			}},
			Children: []godeplugin.Node{
				{
					ID:   ganttCanvasID,
					Type: "canvas",
					Props: godeplugin.NodeProps{
						Canvas: &godeplugin.CanvasProps{
							Label:        "任务排期甘特图",
							WorldWidth:   worldW,
							WorldHeight:  worldH,
							MinZoom:      ganttMinZoom(w),
							MaxZoom:      2.0,
							GridStyle:    "none",
							PanZoom:      true,
							Interactive:  true,
							SceneVersion: sceneVer,
						},
					},
					Events: []string{"canvas.click", "canvas.dblclick"},
				},
				{
					ID:    "wl_gantt_legend",
					Type:  "row",
					Props: godeplugin.NodeProps{Gap: 8},
					Children: []godeplugin.Node{
						{ID: "wl_leg_todo", Type: "badge", Props: godeplugin.NodeProps{Text: "○ 未开始", Tone: "muted"}},
						{ID: "wl_leg_prog", Type: "badge", Props: godeplugin.NodeProps{Text: "● 进行中", Tone: "accent"}},
						{ID: "wl_leg_done", Type: "badge", Props: godeplugin.NodeProps{Text: "✔ 已完成", Tone: "success"}},
					},
				},
			},
		})
	} else {
		// Daily Workload Distribution Cards (clickable day drill-down + clickable task buttons)
		dayCardChildren := make([]godeplugin.Node, 0, 6)
		if len(w.Days) == 0 {
			dayCardChildren = append(dayCardChildren, godeplugin.Node{
				ID: "wl_no_days", Type: "text", Props: godeplugin.NodeProps{Text: "当前周期没有工作日。", Tone: "muted"},
			})
		} else {
			tasksByDay := mapTasksToDays(w)
			dayGroups := groupWorkloadDaysByWeek(w.Days)
			dayIndex := 0
			for rowIdx, group := range dayGroups {
				rowCards := make([]godeplugin.Node, 0, len(group))
				for _, d := range group {
					i := dayIndex
					dayIndex++
					ratio := 0.0
					if d.Capacity > 0 {
						ratio = math.Min(1.0, d.Planned/d.Capacity)
					}
					dayTitle := formatWorkloadDayLabel(d.Date, d.Date == w.Today)
					dayProgLabel := fmt.Sprintf("%s / %s", workloadPlanned(d.Planned, d.Incomplete), workloadHours(d.Capacity))
					dayTone := ""
					daySub := "休息日"
					if d.Capacity > 0 {
						if excess := workloadExcess(d); excess > 0 {
							dayTone = "error"
							daySub = "超载 +" + workloadPlanned(excess, d.Incomplete)
						} else if rem := d.Capacity - d.Planned; rem > 0.01 {
							daySub = "余 " + workloadBalance(rem, d.Incomplete)
						} else {
							daySub = "已排满"
						}
					}
					if dayTone == "" && d.Date == w.Today {
						dayTone = "accent"
					}
					colChildren := make([]godeplugin.Node, 0, 10)
					if period != "day" && godeplugin.ValidSurfaceID("wl_day_drill:"+d.Date) {
						colChildren = append(colChildren, godeplugin.Node{
							ID:     "wl_day_drill:" + d.Date,
							Type:   "button",
							Props:  godeplugin.NodeProps{Text: "查看当日排期 →", Tone: dayTone},
							Events: []string{"activate"},
						})
					}
					colChildren = append(colChildren, godeplugin.Node{
						ID:   fmt.Sprintf("wl_day_prog_%d", i),
						Type: "progress",
						Props: godeplugin.NodeProps{
							Progress: &godeplugin.ProgressProps{
								Value: &ratio,
								Label: dayProgLabel,
							},
						},
					})
					if excess := workloadExcess(d); excess > 0 {
						colChildren = append(colChildren, godeplugin.Node{
							ID:    fmt.Sprintf("wl_day_over_%d", i),
							Type:  "badge",
							Props: godeplugin.NodeProps{Text: truncateUTF8Bytes("超出 "+workloadPlanned(excess, d.Incomplete), 64), Tone: "error"},
						})
					} else if d.Date == w.Today {
						colChildren = append(colChildren, godeplugin.Node{
							ID:    fmt.Sprintf("wl_day_today_%d", i),
							Type:  "badge",
							Props: godeplugin.NodeProps{Text: "今天", Tone: "accent"},
						})
					}
					dayItems := tasksByDay[d.Date]
					if len(dayItems) == 0 {
						idleText := "休息日 / 无排期"
						if d.Capacity > 0 {
							idleText = fmt.Sprintf("空闲缓冲 %s", workloadHours(d.Capacity))
						}
						colChildren = append(colChildren, godeplugin.Node{
							ID:    fmt.Sprintf("wl_day_idle_%d", i),
							Type:  "text",
							Props: godeplugin.NodeProps{Text: idleText, Tone: "muted"},
						})
					} else {
						limit := min(len(dayItems), 5)
						for j := 0; j < limit; j++ {
							it := dayItems[j]
							btnID := fmt.Sprintf("wl_day_open:%d:%s", i, it.Key)
							if godeplugin.ValidSurfaceID(btnID) {
								colChildren = append(colChildren, godeplugin.Node{
									ID:     btnID,
									Type:   "button",
									Props:  godeplugin.NodeProps{Text: truncateRunes(it.Label, 34), Tone: jiraNativeTone(it.Tone)},
									Events: []string{"activate"},
								})
							} else {
								colChildren = append(colChildren, godeplugin.Node{
									ID:    fmt.Sprintf("wl_day_%d_it_%d", i, j),
									Type:  "text",
									Props: godeplugin.NodeProps{Text: "• " + truncateRunes(it.Label, 34), Tone: "muted"},
								})
							}
						}
						if len(dayItems) > limit {
							colChildren = append(colChildren, godeplugin.Node{
								ID:    fmt.Sprintf("wl_day_%d_more", i),
								Type:  "text",
								Props: godeplugin.NodeProps{Text: fmt.Sprintf("…另有 %d 项", len(dayItems)-limit), Tone: "muted"},
							})
						}
					}
					rowCards = append(rowCards, godeplugin.Node{
						ID:       fmt.Sprintf("wl_day_card_%d", i),
						Type:     "card",
						Props:    godeplugin.NodeProps{Grow: 1, Tone: dayTone, Card: &godeplugin.CardProps{Title: truncateUTF8Bytes(dayTitle, 512), Subtitle: truncateUTF8Bytes(daySub, 512)}},
						Children: colChildren,
					})
				}
				dayCardChildren = append(dayCardChildren, godeplugin.Node{
					ID:       fmt.Sprintf("wl_days_row_%d", rowIdx),
					Type:     "row",
					Props:    godeplugin.NodeProps{Gap: 8},
					Children: rowCards,
				})
			}
		}
		children = append(children, godeplugin.Node{
			ID:       "wl_days_card",
			Type:     "card",
			Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "每日排期负荷分布", Subtitle: "点击「查看当日排期 →」下钻单日，点击任意任务直接跳转 Jira 工作台"}},
			Children: dayCardChildren,
		})
	}

	// 3. Scheduled Tasks Detail Card (clickable key -> detail, "+ 记工时" -> worklog tab)
	taskRows := make([]godeplugin.Node, 0, len(w.Tasks)+2)
	if len(w.Tasks) == 0 {
		taskRows = append(taskRows, godeplugin.Node{
			ID: "wl_tasks_empty", Type: "text", Props: godeplugin.NodeProps{Text: "当前周期内暂无已排期任务。", Tone: "muted"},
		})
	} else {
		seenTask := make(map[string]bool, len(w.Tasks))
		shown := 0
		hiddenTasks := 0
		for _, task := range w.Tasks {
			key := strings.ToUpper(strings.TrimSpace(task.ID))
			if key == "" || seenTask[key] || !godeplugin.ValidSurfaceID("wl_log:"+key) || !godeplugin.ValidSurfaceID("wl_open:"+key) {
				continue
			}
			seenTask[key] = true
			if shown >= 40 {
				hiddenTasks++
				continue
			}
			dateSpan := task.StartDate
			if task.EndDate != "" && task.EndDate != task.StartDate {
				dateSpan += " ~ " + task.EndDate
			}
			line := task.Title
			if dateSpan != "" {
				line = truncateRunes(task.Title, 52) + " · " + dateSpan
			}
			rowChildren := []godeplugin.Node{
				{ID: "wl_open:" + key, Type: "button", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(key, 64), Tone: "accent"}, Events: []string{"activate"}},
				{ID: fmt.Sprintf("wl_tk_title_%d", shown), Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(line, 96), Grow: 1}},
			}
			if st := strings.TrimSpace(task.Status); st != "" {
				rowChildren = append(rowChildren, godeplugin.Node{
					ID:    fmt.Sprintf("wl_tk_st_%d", shown),
					Type:  "badge",
					Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(st, 64), Tone: cmp.Or(jiraNativeTone(task.Tone), "muted")},
				})
			}
			rowChildren = append(rowChildren,
				godeplugin.Node{
					ID:    fmt.Sprintf("wl_tk_hr_%d", shown),
					Type:  "badge",
					Props: godeplugin.NodeProps{Text: truncateUTF8Bytes("本期 "+workloadPlanned(task.Hours, task.Incomplete), 64), Tone: "muted"},
				},
				godeplugin.Node{
					ID:     "wl_log:" + key,
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: "+ 记工时", Tone: "accent"},
					Events: []string{"activate"},
				},
			)
			taskRows = append(taskRows, godeplugin.Node{
				ID:       fmt.Sprintf("wl_tk_row_%d", shown),
				Type:     "row",
				Props:    godeplugin.NodeProps{Gap: 6},
				Children: rowChildren,
			})
			shown++
		}
		if hiddenTasks > 0 {
			taskRows = append(taskRows, godeplugin.Node{
				ID: "wl_tasks_more", Type: "text", Props: godeplugin.NodeProps{Text: fmt.Sprintf("…另有 %d 项排期任务未展示，可切换至更小周期或在左侧栏搜索。", hiddenTasks), Tone: "muted"},
			})
		}
	}
	children = append(children, godeplugin.Node{
		ID:       "wl_tasks_card",
		Type:     "card",
		Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: fmt.Sprintf("排期任务明细 (%d)", len(w.Tasks)), Subtitle: "点击左侧工单号查看详情，点击「+ 记工时」直达工时 Tab"}},
		Children: taskRows,
	})

	// 4. Pending / Needs Details Card
	if len(w.Pending) > 0 {
		pendRows := make([]godeplugin.Node, 0, len(w.Pending)+1)
		seenPend := make(map[string]bool, len(w.Pending))
		shown := 0
		hiddenPend := 0
		for _, item := range w.Pending {
			key := strings.ToUpper(strings.TrimSpace(item.ID))
			if key == "" || seenPend[key] || !godeplugin.ValidSurfaceID("wl_fix:"+key) || !godeplugin.ValidSurfaceID("wl_open_pd:"+key) {
				continue
			}
			seenPend[key] = true
			if shown >= 30 {
				hiddenPend++
				continue
			}
			desc := item.Title
			if item.Subtitle != "" {
				desc = truncateRunes(item.Title, 52) + " · " + item.Subtitle
			}
			pendRows = append(pendRows, godeplugin.Node{
				ID:    fmt.Sprintf("wl_pd_row_%d", shown),
				Type:  "row",
				Props: godeplugin.NodeProps{Gap: 6},
				Children: []godeplugin.Node{
					{ID: "wl_open_pd:" + key, Type: "button", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(key, 64), Tone: "warning"}, Events: []string{"activate"}},
					{ID: fmt.Sprintf("wl_pd_title_%d", shown), Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(desc, 96), Grow: 1}},
					{ID: "wl_fix:" + key, Type: "button", Props: godeplugin.NodeProps{Text: "去工作台补全 →"}, Events: []string{"activate"}},
				},
			})
			shown++
		}
		if hiddenPend > 0 {
			pendRows = append(pendRows, godeplugin.Node{
				ID: "wl_pending_more", Type: "text", Props: godeplugin.NodeProps{Text: fmt.Sprintf("…另有 %d 项待补全工单未展示。", hiddenPend), Tone: "muted"},
			})
		}
		if len(pendRows) > 0 {
			children = append(children, godeplugin.Node{
				ID:       "wl_pending_card",
				Type:     "card",
				Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: fmt.Sprintf("待补全日期 / 预估 (%d)", len(w.Pending)), Subtitle: "补全开始日期、截止日期或原始预估后将自动计入负荷"}},
				Children: pendRows,
			})
		}
	}

	return &godeplugin.Node{
		ID:       "wl_root",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 14, Gap: 10},
		Children: children,
	}
}

func (s *workloadPanelSession) Event(ctx context.Context, req godeplugin.EventRequest) (godeplugin.EventResult, error) {
	var idVal struct {
		ID string `json:"id"`
	}
	needsRefresh := false
	var effects []godeplugin.Effect

	shiftAnchor := func(dir int) {
		s.mu.Lock()
		period := s.period
		anchor, err := time.Parse(time.DateOnly, s.anchorDate)
		if err != nil {
			anchor = time.Now()
		}
		switch period {
		case "month":
			anchor = time.Date(anchor.Year(), anchor.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, dir, 0)
		case "week":
			anchor = anchor.AddDate(0, 0, dir*7)
		default:
			anchor = anchor.AddDate(0, 0, dir)
		}
		s.anchorDate = anchor.Format(time.DateOnly)
		s.notice = ""
		s.mu.Unlock()
		s.reloadWorkload(ctx, false, false)
	}

	openWorkspaceIssue := func(key, tab string) {
		key = strings.ToUpper(strings.TrimSpace(key))
		if !jiraKeyExactRe.MatchString(key) {
			return
		}
		if s.plugin.actionEnabled() {
			payload := key
			if tab != "" {
				payload = key + "|" + tab
			}
			effects = []godeplugin.Effect{{
				ID:          "wl_open_issue",
				Type:        "plugin.action",
				ActionID:    "open_workspace",
				Payload:     payload,
				DocumentURI: pluginRoot + "jira/" + key,
			}}
		} else {
			s.mu.Lock()
			s.notice = "请升级 Gode 至 v0.7.30+ 以一键跳转到 Jira 工作台（当前可在左侧栏点击 " + key + "）"
			s.markViewsDirtyLocked()
			s.mu.Unlock()
			needsRefresh = true
		}
	}

	drillToDay := func(dateStr string) {
		if _, err := time.Parse(time.DateOnly, dateStr); err != nil {
			return
		}
		s.mu.Lock()
		s.period = "day"
		s.anchorDate = dateStr
		s.notice = ""
		s.mu.Unlock()
		s.reloadWorkload(ctx, false, false)
		needsRefresh = true
	}

	switch {
	case req.NodeID == "wl_period" && req.Type == "select":
		if json.Unmarshal(req.Payload, &idVal) == nil && (idVal.ID == "day" || idVal.ID == "week" || idVal.ID == "month") {
			s.mu.Lock()
			changed := s.period != idVal.ID
			s.period = idVal.ID
			s.notice = ""
			s.mu.Unlock()
			if changed {
				s.reloadWorkload(ctx, false, false)
				needsRefresh = true
			}
		}

	case req.NodeID == "wl_view_mode" && req.Type == "select":
		if json.Unmarshal(req.Payload, &idVal) == nil && (idVal.ID == "gantt" || idVal.ID == "cards") {
			if idVal.ID == "gantt" && !s.hasCanvas {
				break
			}
			s.mu.Lock()
			changed := s.viewMode != idVal.ID
			s.viewMode = idVal.ID
			if changed {
				s.markViewsDirtyLocked()
			}
			s.mu.Unlock()
			if changed {
				needsRefresh = true
			}
		}

	case req.NodeID == ganttCanvasID && (req.Type == "canvas.click" || req.Type == "canvas.dblclick"):
		var click godeplugin.CanvasClickPayload
		if json.Unmarshal(req.Payload, &click) == nil && click.HitID != "" {
			if dateStr, ok := strings.CutPrefix(click.HitID, "day:"); ok {
				drillToDay(dateStr)
			} else if key, ok := strings.CutPrefix(click.HitID, "task:"); ok {
				openWorkspaceIssue(key, "")
			}
		}

	case strings.HasPrefix(req.NodeID, "wl_day_drill:") && req.Type == "activate":
		if dateStr, ok := strings.CutPrefix(req.NodeID, "wl_day_drill:"); ok {
			drillToDay(dateStr)
		}

	case strings.HasPrefix(req.NodeID, "wl_day_open:") && req.Type == "activate":
		parts := strings.Split(req.NodeID, ":")
		if len(parts) == 3 {
			openWorkspaceIssue(parts[2], "")
		}

	case (strings.HasPrefix(req.NodeID, "wl_open:") || strings.HasPrefix(req.NodeID, "wl_open_pd:")) && req.Type == "activate":
		rawKey, ok := strings.CutPrefix(req.NodeID, "wl_open:")
		if !ok {
			rawKey, _ = strings.CutPrefix(req.NodeID, "wl_open_pd:")
		}
		openWorkspaceIssue(rawKey, "")

	case req.NodeID == "wl_prev" && req.Type == "activate":
		shiftAnchor(-1)
		needsRefresh = true

	case req.NodeID == "wl_next" && req.Type == "activate":
		shiftAnchor(1)
		needsRefresh = true

	case req.NodeID == "wl_today" && req.Type == "activate":
		s.mu.Lock()
		s.anchorDate = time.Now().Format(time.DateOnly)
		s.notice = ""
		s.mu.Unlock()
		s.reloadWorkload(ctx, false, false)
		needsRefresh = true

	case req.NodeID == "wl_refresh" && req.Type == "activate":
		if cl, _, _ := s.plugin.getClient(); cl != nil {
			cl.jiraCache.invalidateWorkloads()
		}
		s.reloadWorkload(ctx, true, false)
		needsRefresh = true

	case req.NodeID == "dismiss_err" && req.Type == "activate":
		s.mu.Lock()
		s.errMsg = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		needsRefresh = true

	case req.NodeID == "dismiss_notice" && req.Type == "activate":
		s.mu.Lock()
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		needsRefresh = true

	case (strings.HasPrefix(req.NodeID, "wl_log:") || strings.HasPrefix(req.NodeID, "wl_fix:")) && req.Type == "activate":
		rawKey, ok := strings.CutPrefix(req.NodeID, "wl_log:")
		if !ok {
			rawKey, _ = strings.CutPrefix(req.NodeID, "wl_fix:")
		}
		openWorkspaceIssue(rawKey, "worklog")
	}

	var effList *godeplugin.EffectList
	if len(effects) > 0 {
		el := godeplugin.EffectList(effects)
		effList = &el
	}

	s.mu.Lock()
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		ver = 1
	}
	if !needsRefresh {
		s.mu.Unlock()
		return godeplugin.EventResult{
			State:       godeplugin.State{StateID: "panel"},
			Effects:     effList,
			OpID:        req.OpID,
			Refresh:     "none",
			ViewVersion: ver,
		}, nil
	}
	ver++
	s.viewVersions[req.ViewID] = ver
	delete(s.viewDirty, req.ViewID)
	for vid := range s.viewVersions {
		if vid != req.ViewID {
			s.viewDirty[vid] = true
		}
	}
	s.mu.Unlock()
	return godeplugin.EventResult{
		State:       godeplugin.State{StateID: "panel"},
		Effects:     effList,
		OpID:        req.OpID,
		Refresh:     "view",
		ViewVersion: ver,
	}, nil
}

func workloadMatchesTarget(w *workload, period, anchor string) bool {
	if w == nil || w.Period != period {
		return false
	}
	return workloadCacheKey(w.Period, w.anchor.Format(time.DateOnly)) == workloadCacheKey(period, anchor)
}

func formatWorkloadHeaderRange(period, anchor string) string {
	switch period {
	case "day":
		return "今日排期 · " + anchor
	case "month":
		if len(anchor) >= 7 {
			return "本月排期 · " + anchor[:7]
		}
		return "本月排期"
	default:
		if d, err := time.Parse(time.DateOnly, anchor); err == nil {
			daysSinceMonday := (int(d.Weekday()) + 6) % 7
			start := d.AddDate(0, 0, -daysSinceMonday)
			end := start.AddDate(0, 0, 6)
			return fmt.Sprintf("本周排期 · %s - %s", start.Format("01/02"), end.Format("01/02"))
		}
		return "本周排期 · " + anchor
	}
}

func groupWorkloadDaysByWeek(days []godeplugin.ScheduleDay) [][]godeplugin.ScheduleDay {
	if len(days) == 0 {
		return nil
	}
	var groups [][]godeplugin.ScheduleDay
	var curKey string
	for _, d := range days {
		weekKey := ""
		if t, err := time.Parse(time.DateOnly, d.Date); err == nil {
			y, wk := t.ISOWeek()
			weekKey = fmt.Sprintf("%04d-W%02d", y, wk)
		}
		if len(groups) == 0 || (weekKey != "" && weekKey != curKey) || len(groups[len(groups)-1]) >= 5 {
			groups = append(groups, []godeplugin.ScheduleDay{d})
			curKey = weekKey
		} else {
			groups[len(groups)-1] = append(groups[len(groups)-1], d)
		}
	}
	return groups
}

func formatWorkloadDayLabel(dateStr string, isToday bool) string {
	t, err := time.Parse(time.DateOnly, dateStr)
	if err != nil {
		return dateStr
	}
	weekdays := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	lbl := fmt.Sprintf("%s %s", weekdays[t.Weekday()], t.Format("01/02"))
	if isToday {
		lbl += " · 今天"
	}
	return lbl
}

type wlDayTaskItem struct {
	Key   string
	Label string
	Tone  string
}

func mapTasksToDays(w *workload) map[string][]wlDayTaskItem {
	out := make(map[string][]wlDayTaskItem, len(w.Days))
	for _, task := range w.Tasks {
		key := strings.ToUpper(strings.TrimSpace(task.ID))
		if key == "" {
			continue
		}
		activeDays := 0
		for _, d := range w.Days {
			if d.Capacity > 0 && d.Date >= task.StartDate && d.Date <= task.EndDate {
				activeDays++
			}
		}
		if activeDays == 0 {
			continue
		}
		perDay := task.Hours / float64(activeDays)
		item := wlDayTaskItem{
			Key:   key,
			Label: fmt.Sprintf("%s (%s)", key, workloadPlanned(perDay, task.Incomplete)),
			Tone:  task.Tone,
		}
		for _, d := range w.Days {
			if d.Capacity > 0 && d.Date >= task.StartDate && d.Date <= task.EndDate {
				out[d.Date] = append(out[d.Date], item)
			}
		}
	}
	return out
}
