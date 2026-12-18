package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type slackPanelViewModel struct {
	Configured     bool
	BackendLabel   string
	Tab            string // "channels" | "dms" | "search"
	FilterMode     string // "default" | "im_only" | "mpim_only" | "pinned" | "alpha" | "hidden"
	Query          string
	Channels       []Channel
	ActiveChannel  *Channel
	Messages       []Message
	HasMoreMsgs    bool
	NextMsgCursor  string
	ThreadTS       string
	ThreadMessages []Message
	SearchHits     []SearchHit
	Loading        bool
	LoadingLabel   string
	PendingID      string
	HideJoinNoise  bool
	HiddenCount    int
	Notice         string
	NoticeTone     string
	Error          string
	LastLatencyMs  int64
}

type slackWorkspaceSession struct {
	plugin     *SlackPlugin
	id         string
	renderer   string
	hasWidgets bool

	mu             sync.Mutex
	closed         bool
	viewVersions   map[string]uint64
	viewDirty      map[string]bool
	tab            string
	filterMode     string
	query          string
	rawChannels    []Channel
	channelMeta    map[string]Channel
	activeID       string
	pendingID      string
	messages       []Message
	hasMoreMsgs    bool
	nextMsgCursor  string
	threadTS       string
	threadMessages []Message
	searchHits     []SearchHit
	draftText      string
	replyDraft     string
	loading        bool
	loadingLabel   string
	loadingSeq     uint64
	notice         string
	noticeTone     string
	errMsg         string
}

func (p *SlackPlugin) setWorkspaceTarget(ctx context.Context, channelID, threadTS string) {
	channelID = strings.TrimSpace(channelID)
	threadTS = strings.TrimSpace(threadTS)
	p.workspaceMu.Lock()
	if channelID != "" {
		p.workspaceTarget = channelID
		p.workspaceThreadTS = threadTS
	}
	sessions := make([]*slackWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	if channelID == "" || len(sessions) == 0 {
		return
	}
	for _, s := range sessions {
		s.triggerSelectChannel(ctx, channelID, threadTS, false)
	}
}

func (p *SlackPlugin) setWorkspaceSearch(ctx context.Context, query string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return
	}
	p.workspaceMu.Lock()
	sessions := make([]*slackWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	for _, s := range sessions {
		s.triggerSearch(ctx, query, false)
	}
}

func (p *SlackPlugin) closeChannelInWorkspaces(channelID string) {
	p.workspaceMu.Lock()
	sessions := make([]*slackWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	for _, s := range sessions {
		s.mu.Lock()
		if strings.EqualFold(s.activeID, channelID) {
			s.activeID = ""
			s.messages = nil
			s.threadTS = ""
			s.threadMessages = nil
			s.notice = "已隐藏并关闭该会话"
			s.noticeTone = "info"
		}
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
	}
}

func (p *SlackPlugin) invalidateWorkspaceSessions() {
	p.workspaceMu.Lock()
	sessions := make([]*slackWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	for _, s := range sessions {
		s.mu.Lock()
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
	}
}

// Open implements godeplugin.Provider for the pure native Slack Workspace panel.
func (p *SlackPlugin) Open(ctx context.Context, req godeplugin.OpenRequest, source godeplugin.Snapshot) (godeplugin.Session, godeplugin.State, error) {
	if ctx.Err() != nil {
		return nil, godeplugin.State{}, ctx.Err()
	}
	if req.Mode != "panel" || req.ProviderID != slackWorkspacePanel || req.Source != nil || source != nil {
		return nil, godeplugin.State{}, &godeplugin.RPCError{Code: godeplugin.CodeUnsupported, Message: "不支持的面板入口"}
	}

	s := &slackWorkspaceSession{
		plugin:       p,
		id:           req.SessionID,
		renderer:     req.Renderer,
		hasWidgets:   slices.Contains(req.EffectiveRenderCapabilities(), godeplugin.CapabilityWidgets),
		viewVersions: map[string]uint64{},
		viewDirty:    map[string]bool{},
		tab:          "channels",
		filterMode:   "default",
		channelMeta:  map[string]Channel{},
	}

	p.workspaceMu.Lock()
	if p.workspaceSessions == nil {
		p.workspaceSessions = map[string]*slackWorkspaceSession{}
	}
	p.workspaceSessions[s.id] = s
	targetCh := p.workspaceTarget
	targetTS := p.workspaceThreadTS
	p.workspaceMu.Unlock()

	s.loadInitial(ctx, targetCh, targetTS)
	return s, godeplugin.State{StateID: "panel"}, nil
}

func (s *slackWorkspaceSession) Close(context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()

	s.plugin.workspaceMu.Lock()
	delete(s.plugin.workspaceSessions, s.id)
	s.plugin.workspaceMu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) markViewsDirtyLocked() {
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	for vid := range s.viewVersions {
		s.viewDirty[vid] = true
	}
}

func (s *slackWorkspaceSession) invalidateHost() {
	s.mu.Lock()
	hasRendered := len(s.viewVersions) > 0
	s.mu.Unlock()
	if !hasRendered {
		return
	}
	s.plugin.mu.RLock()
	srv := s.plugin.server
	hasEv := s.plugin.hasEvents
	s.plugin.mu.RUnlock()
	if srv != nil && hasEv {
		_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Revision: 0, Refresh: "view"})
	}
}

// runAsyncOrSync executes a slow backend operation asynchronously (showing an instant
// native indeterminate progress bar and calling srv.Invalidate on completion) when
// events/1 is negotiated, or synchronously in unit tests without an event stream.
func (s *slackWorkspaceSession) runAsyncOrSync(ctx context.Context, label string, pendingID string, fn func(context.Context)) {
	if !s.plugin.eventsEnabled() {
		fn(ctx)
		return
	}
	s.mu.Lock()
	s.loading = true
	s.loadingLabel = label
	s.loadingSeq++
	seq := s.loadingSeq
	if pendingID != "" {
		s.pendingID = pendingID
	}
	s.errMsg = ""
	s.markViewsDirtyLocked()
	s.mu.Unlock()

	s.invalidateHost()

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		fn(bgCtx)

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		if s.loadingSeq == seq {
			s.loading = false
			s.loadingLabel = ""
			s.pendingID = ""
		}
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
	}()
}

func (s *slackWorkspaceSession) loadInitial(ctx context.Context, targetCh, targetTS string) {
	b := s.plugin.getBackend()
	if b == nil || !b.Configured() {
		return
	}
	// If targetCh is a DM (starts with D) or cached as im/mpim, open the DMs tab directly.
	if targetCh != "" {
		if ch, ok := s.plugin.cache.LookupChannel(targetCh); ok && (ch.Kind == "im" || ch.Kind == "mpim") {
			s.mu.Lock()
			s.tab = "dms"
			s.mu.Unlock()
		} else if strings.HasPrefix(strings.ToUpper(targetCh), "D") {
			s.mu.Lock()
			s.tab = "dms"
			s.mu.Unlock()
		}
	}

	types := s.channelTypesForTab(s.currentTab())
	if cached, ok := s.plugin.cache.GetChannels(types); ok {
		s.applyRawChannels(cached.Channels)
		chID := strings.TrimSpace(targetCh)
		if chID == "" {
			vis := s.visibleChannelsLockedCopy()
			if len(vis) > 0 {
				chID = vis[0].ID
			}
		}
		if chID != "" {
			s.triggerSelectChannel(ctx, chID, targetTS, false)
		}
		return
	}

	s.runAsyncOrSync(ctx, "正在连接 Slack 并拉取会话列表…", targetCh, func(bg context.Context) {
		if err := s.reloadChannelsSync(bg, false); err != nil {
			return
		}
		chID := strings.TrimSpace(targetCh)
		if chID == "" {
			vis := s.visibleChannelsLockedCopy()
			if len(vis) > 0 {
				chID = vis[0].ID
			}
		}
		if chID != "" {
			_ = s.selectChannelSync(bg, chID, false)
			if targetTS != "" {
				_ = s.openThreadSync(bg, chID, targetTS, false)
			}
		}
	})
}

func (s *slackWorkspaceSession) currentTab() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tab
}

func (s *slackWorkspaceSession) channelTypesForTab(tab string) string {
	if tab == "dms" {
		return "im,mpim"
	}
	return "public_channel,private_channel"
}

func (s *slackWorkspaceSession) applyRawChannels(channels []Channel) {
	s.mu.Lock()
	s.rawChannels = slices.Clone(channels)
	for _, ch := range channels {
		s.channelMeta[ch.ID] = ch
	}
	s.mu.Unlock()
}

func (s *slackWorkspaceSession) visibleChannelsLockedCopy() []Channel {
	s.mu.Lock()
	raw := slices.Clone(s.rawChannels)
	fm := s.filterMode
	s.mu.Unlock()
	page := s.plugin.organizeChannels(ChannelPage{Channels: raw}, fm, fm == "hidden")
	return page.Channels
}

func (s *slackWorkspaceSession) reloadChannelsSync(ctx context.Context, refresh bool) error {
	tab := s.currentTab()
	if tab == "search" {
		tab = "channels"
	}
	types := s.channelTypesForTab(tab)
	if !refresh {
		if cached, ok := s.plugin.cache.GetChannels(types); ok {
			s.applyRawChannels(cached.Channels)
			return nil
		}
	}
	b := s.plugin.getBackend()
	if b == nil || !b.Configured() {
		return fmt.Errorf("Slack 未配置")
	}
	page, err := b.ListChannels(ctx, types, "", 30)
	if err != nil {
		s.setError("加载会话列表失败: " + err.Error())
		return err
	}
	s.plugin.cache.PutChannels(types, page)
	s.applyRawChannels(page.Channels)
	s.mu.Lock()
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) triggerSelectChannel(ctx context.Context, channelID, threadTS string, refresh bool) {
	channelID = strings.TrimSpace(channelID)
	threadTS = strings.TrimSpace(threadTS)
	if channelID == "" {
		return
	}
	s.plugin.markRecent(channelID)

	// Fast path: if messages (and optional thread) are already cached and no refresh requested, switch instantly.
	if !refresh {
		if _, ok := s.plugin.cache.GetMessages(channelID); ok {
			if threadTS == "" {
				_ = s.selectChannelSync(ctx, channelID, false)
				s.mu.Lock()
				s.markViewsDirtyLocked()
				s.mu.Unlock()
				s.invalidateHost()
				return
			}
			if _, tok := s.plugin.cache.GetThread(channelID, threadTS); tok {
				_ = s.selectChannelSync(ctx, channelID, false)
				_ = s.openThreadSync(ctx, channelID, threadTS, false)
				s.mu.Lock()
				s.markViewsDirtyLocked()
				s.mu.Unlock()
				s.invalidateHost()
				return
			}
		}
	}

	label := "正在拉取会话消息…"
	if ch, ok := s.lookupChannelMeta(channelID); ok {
		label = fmt.Sprintf("正在拉取 %s 的消息…", truncateRunes(formatChannelDisplay(ch), 28))
	}
	s.runAsyncOrSync(ctx, label, channelID, func(bg context.Context) {
		_ = s.selectChannelSync(bg, channelID, refresh)
		if threadTS != "" {
			_ = s.openThreadSync(bg, channelID, threadTS, refresh)
		}
	})
}

func (s *slackWorkspaceSession) lookupChannelMeta(channelID string) (Channel, bool) {
	s.mu.Lock()
	ch, ok := s.channelMeta[channelID]
	s.mu.Unlock()
	if ok && ch.ID != "" {
		return ch, true
	}
	return s.plugin.cache.LookupChannel(channelID)
}

func (s *slackWorkspaceSession) selectChannelSync(ctx context.Context, channelID string, refresh bool) error {
	page, err := s.plugin.cachedReadChannel(ctx, channelID, "", 20, refresh)
	if err != nil {
		s.setError("读取消息失败: " + err.Error())
		return err
	}

	s.mu.Lock()
	ch := s.channelMeta[channelID]
	if ch.ID == "" {
		if cached, ok := s.plugin.cache.LookupChannel(channelID); ok {
			ch = cached
		} else {
			ch = Channel{ID: channelID, Name: page.ChannelName, Kind: "public"}
		}
	}
	if ch.Name == "" {
		ch.Name = page.ChannelName
	}
	if ch.Name == "" {
		ch.Name = channelID
	}
	ch.Pinned = s.plugin.isPinned(ch)
	s.channelMeta[channelID] = ch
	s.activeID = channelID
	s.messages = sortMessagesChronologically(page.Messages)
	s.hasMoreMsgs = page.HasMore
	s.nextMsgCursor = page.NextCursor
	s.threadTS = ""
	s.threadMessages = nil
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) openThreadSync(ctx context.Context, channelID, threadTS string, refresh bool) error {
	page, err := s.plugin.cachedReadThread(ctx, channelID, threadTS, "", 30, refresh)
	if err != nil {
		s.setError("读取 Thread 失败: " + err.Error())
		return err
	}
	s.mu.Lock()
	s.threadTS = threadTS
	s.threadMessages = sortMessagesChronologically(page.Messages)
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) triggerSearch(ctx context.Context, query string, refresh bool) {
	query = strings.TrimSpace(query)
	s.mu.Lock()
	s.tab = "search"
	s.query = query
	s.mu.Unlock()
	if query == "" {
		s.mu.Lock()
		s.searchHits = nil
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
		return
	}
	s.runAsyncOrSync(ctx, fmt.Sprintf("正在跨频道搜索 %q…", truncateRunes(query, 24)), "", func(bg context.Context) {
		page, err := s.plugin.cachedSearch(bg, query, 15, refresh)
		if err != nil {
			s.setError("搜索失败: " + err.Error())
			return
		}
		s.mu.Lock()
		s.searchHits = page.Hits
		s.errMsg = ""
		s.notice = fmt.Sprintf("找到 %d 条匹配消息", len(page.Hits))
		s.noticeTone = "info"
		s.mu.Unlock()
	})
}

func (s *slackWorkspaceSession) setError(msg string) {
	s.mu.Lock()
	s.errMsg = msg
	s.notice = ""
	s.mu.Unlock()
}

func (s *slackWorkspaceSession) setNotice(msg, tone string) {
	s.mu.Lock()
	s.notice = msg
	s.noticeTone = tone
	s.errMsg = ""
	s.mu.Unlock()
}

func (s *slackWorkspaceSession) snapshotViewModel() slackPanelViewModel {
	b := s.plugin.getBackend()
	configured := b != nil && b.Configured()
	label := "未配置"
	var latencyMs int64
	if b != nil {
		label = b.StatusLabel()
		latencyMs = b.Stats().LastLatency.Milliseconds()
	}

	s.mu.Lock()
	rawCh := slices.Clone(s.rawChannels)
	fm := s.filterMode
	activeID := s.activeID
	activeCh, hasMeta := s.channelMeta[activeID]
	msgs := slices.Clone(s.messages)
	vm := slackPanelViewModel{
		Configured:     configured,
		BackendLabel:   label,
		Tab:            s.tab,
		FilterMode:     fm,
		Query:          s.query,
		HasMoreMsgs:    s.hasMoreMsgs,
		NextMsgCursor:  s.nextMsgCursor,
		ThreadTS:       s.threadTS,
		ThreadMessages: slices.Clone(s.threadMessages),
		SearchHits:     slices.Clone(s.searchHits),
		Loading:        s.loading,
		LoadingLabel:   s.loadingLabel,
		PendingID:      s.pendingID,
		HideJoinNoise:  s.plugin.shouldHideJoinNoise(),
		HiddenCount:    s.plugin.hiddenCount(),
		Notice:         s.notice,
		NoticeTone:     s.noticeTone,
		Error:          s.errMsg,
		LastLatencyMs:  latencyMs,
	}
	s.mu.Unlock()

	page := s.plugin.organizeChannels(ChannelPage{Channels: rawCh}, fm, fm == "hidden")
	vm.Channels = page.Channels
	if activeID != "" {
		if !hasMeta {
			activeCh = Channel{ID: activeID, Name: activeID, Kind: "public"}
		}
		activeCh.Pinned = s.plugin.isPinned(activeCh)
		vm.ActiveChannel = &activeCh
	}
	vm.Messages = s.plugin.filterVisibleMessages(activeID, msgs)
	return vm
}

func (s *slackWorkspaceSession) View(ctx context.Context, req godeplugin.ViewRequest) (godeplugin.ViewResult, error) {
	if ctx.Err() != nil {
		return godeplugin.ViewResult{}, ctx.Err()
	}
	vm := s.snapshotViewModel()
	s.mu.Lock()
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		// Protocol requires every new ViewID to start at ViewVersion == 1.
		ver = 1
		delete(s.viewDirty, req.ViewID)
	} else if s.viewDirty[req.ViewID] {
		ver++
		delete(s.viewDirty, req.ViewID)
	}
	s.viewVersions[req.ViewID] = ver
	draft := s.draftText
	replyDraft := s.replyDraft
	s.mu.Unlock()

	if s.hasWidgets {
		return godeplugin.ViewResult{
			ViewVersion: ver,
			Root:        s.nativeWidgetsView(vm, draft, replyDraft),
		}, nil
	}
	return godeplugin.ViewResult{
		ViewVersion: ver,
		Root:        s.nativeClassicView(vm, draft),
	}, nil
}

func filterOptionsForTab(tab string, hiddenCount int) []godeplugin.Option {
	hiddenTitle := "已隐藏会话"
	if hiddenCount > 0 {
		hiddenTitle = fmt.Sprintf("已隐藏会话 (%d)", hiddenCount)
	}
	if tab == "dms" {
		return []godeplugin.Option{
			{ID: "default", Title: "私信优先（手动→最近→1v1）"},
			{ID: "im_only", Title: "仅 1v1 私信"},
			{ID: "mpim_only", Title: "仅多人群聊"},
			{ID: "pinned", Title: "仅已置顶"},
			{ID: "alpha", Title: "按名称 A→Z"},
			{ID: "hidden", Title: hiddenTitle},
		}
	}
	return []godeplugin.Option{
		{ID: "default", Title: "默认（置顶→手动→最近）"},
		{ID: "pinned", Title: "仅已置顶"},
		{ID: "alpha", Title: "按名称 A→Z"},
		{ID: "hidden", Title: hiddenTitle},
	}
}

// nativeWidgetsView builds the pure native Gode M0-M4 ui.widgets/1 Slack workbench.
func (s *slackWorkspaceSession) nativeWidgetsView(vm slackPanelViewModel, draft, replyDraft string) *godeplugin.Node {
	if !vm.Configured {
		return &godeplugin.Node{
			ID:    "workspace",
			Type:  "column",
			Props: godeplugin.NodeProps{Padding: 14, Gap: 10},
			Children: []godeplugin.Node{
				{
					ID:    "unconfigured_card",
					Type:  "card",
					Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "Slack 尚未配置", Subtitle: "默认使用本机 Claude Code (claude.ai Slack) 零审批中转"}},
					Children: []godeplugin.Node{
						{ID: "unconfigured_msg", Type: "text", Props: godeplugin.NodeProps{Text: "请确认本机已安装 Claude Code 且 claude.ai Slack 已连接，或在插件设置切换为 Slack Token 模式。", Tone: "warning"}},
						{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "重新检查连接"}, Events: []string{"activate"}},
					},
				},
			},
		}
	}

	// Left pane: tabs + sort/filter selector + searchable list
	leftChildren := []godeplugin.Node{
		{
			ID:   "sb_tabs",
			Type: "tabs",
			Props: godeplugin.NodeProps{
				Selected: vm.Tab,
				Items: []godeplugin.Option{
					{ID: "channels", Title: "频道"},
					{ID: "dms", Title: "私信"},
					{ID: "search", Title: "搜索"},
				},
			},
			Events: []string{"select"},
		},
	}

	if vm.Tab == "search" {
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:    "search_row",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "search_input", Type: "input", Props: godeplugin.NodeProps{Value: vm.Query, Placeholder: "输入关键词搜索 Slack 消息…", Grow: 1}, Events: []string{"change"}},
				{ID: "search_submit", Type: "button", Props: godeplugin.NodeProps{Text: "搜索"}, Events: []string{"activate"}},
			},
		})
		hitItems := make([]godeplugin.ListItem, 0, len(vm.SearchHits))
		for i, h := range vm.SearchHits {
			hitID := fmt.Sprintf("hit_%d_%s", i, sanitizeSurfaceToken(h.ChannelID))
			title := "#" + h.ChannelName
			if h.ChannelName == "" {
				title = h.ChannelID
			}
			hitItems = append(hitItems, godeplugin.ListItem{
				ID:       hitID,
				Title:    title + " · " + h.Author,
				Subtitle: truncateRunes(h.Text, 80),
				Badge:    truncateRunes(h.TimeText, 24),
				Tone:     "accent",
			})
		}
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:     "hit_list",
			Type:   "list",
			Props:  godeplugin.NodeProps{List: &godeplugin.ListProps{Items: hitItems}},
			Events: []string{"list.select", "list.activate"},
		})
	} else {
		opts := filterOptionsForTab(vm.Tab, vm.HiddenCount)
		selectedFilter := vm.FilterMode
		if !slices.ContainsFunc(opts, func(o godeplugin.Option) bool { return o.ID == selectedFilter }) {
			selectedFilter = opts[0].ID
		}
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:     "filter_select",
			Type:   "select",
			Props:  godeplugin.NodeProps{Label: "排序/筛选", Value: selectedFilter, Options: opts},
			Events: []string{"change"},
		})

		listItems := make([]godeplugin.ListItem, 0, len(vm.Channels))
		selectedID := ""
		targetSelected := vm.PendingID
		if targetSelected == "" && vm.ActiveChannel != nil {
			targetSelected = vm.ActiveChannel.ID
		}
		for _, ch := range vm.Channels {
			itemID := "ch_" + sanitizeSurfaceToken(ch.ID)
			badge := ""
			tone := ""
			if vm.Loading && vm.PendingID != "" && strings.EqualFold(ch.ID, vm.PendingID) {
				badge = "拉取中"
				tone = "accent"
			} else if ch.Pinned {
				badge = "置顶"
				tone = "accent"
			} else if ch.Kind == "private" {
				badge = "私密"
				tone = "muted"
			} else if ch.Kind == "mpim" {
				badge = "群聊"
				tone = "muted"
			}
			listItems = append(listItems, godeplugin.ListItem{
				ID:       itemID,
				Title:    truncateRunes(formatChannelDisplay(ch), 36),
				Subtitle: truncateRunes(firstNonEmpty(ch.Topic, ch.Purpose, ch.ID), 54),
				Badge:    badge,
				Tone:     tone,
			})
			if targetSelected != "" && strings.EqualFold(ch.ID, targetSelected) {
				selectedID = itemID
			}
		}
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:     "channel_list",
			Type:   "list",
			Props:  godeplugin.NodeProps{List: &godeplugin.ListProps{Items: listItems, Selected: selectedID, Searchable: true}},
			Events: []string{"list.select", "list.activate"},
		})
	}

	leftPane := godeplugin.Node{
		ID:       "left_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 10, Gap: 8},
		Children: leftChildren,
	}

	// Right pane: header + sort/hide toolbar + native progress bar + messages + thread + composer
	rightChildren := []godeplugin.Node{}
	headerTitle := "选择一个 Slack 会话开始聊天"
	headerSub := vm.BackendLabel
	if vm.ActiveChannel != nil {
		headerTitle = formatChannelDisplay(*vm.ActiveChannel)
		if vm.ActiveChannel.Topic != "" {
			headerSub = truncateRunes(vm.ActiveChannel.Topic, 120)
		} else if vm.LastLatencyMs > 0 {
			headerSub = fmt.Sprintf("%s · 最近同步 %dms", vm.BackendLabel, vm.LastLatencyMs)
		}
	}

	headerRow := []godeplugin.Node{
		{ID: "ch_title", Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(headerTitle, 48), Tone: "accent", Grow: 1}},
		{ID: "mode_badge", Type: "badge", Props: godeplugin.NodeProps{Text: truncateRunes(vm.BackendLabel, 28), Tone: "success"}},
		{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "刷新"}, Events: []string{"activate"}},
	}
	rightChildren = append(rightChildren, godeplugin.Node{
		ID:       "right_toolbar",
		Type:     "row",
		Props:    godeplugin.NodeProps{Gap: 8},
		Children: headerRow,
	})

	if vm.ActiveChannel != nil {
		pinLabel := "★ 置顶"
		if vm.ActiveChannel.Pinned {
			pinLabel = "取消置顶"
		}
		hideID := "hide_channel"
		hideLabel := "✕ 隐藏会话"
		if vm.FilterMode == "hidden" || s.plugin.isHidden(*vm.ActiveChannel) {
			hideID = "unhide_channel"
			hideLabel = "↩ 恢复显示"
		}
		noiseLabel := "已隐藏加入提示"
		if !vm.HideJoinNoise {
			noiseLabel = "隐藏加入提示"
		}
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "ch_manage_row",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "toggle_pin", Type: "button", Props: godeplugin.NodeProps{Text: pinLabel}, Events: []string{"activate"}},
				{ID: "move_up", Type: "button", Props: godeplugin.NodeProps{Text: "↑ 上移"}, Events: []string{"activate"}},
				{ID: "move_down", Type: "button", Props: godeplugin.NodeProps{Text: "↓ 下移"}, Events: []string{"activate"}},
				{ID: hideID, Type: "button", Props: godeplugin.NodeProps{Text: hideLabel}, Events: []string{"activate"}},
				{ID: "close_active", Type: "button", Props: godeplugin.NodeProps{Text: "关闭视图"}, Events: []string{"activate"}},
				{ID: "toggle_noise", Type: "button", Props: godeplugin.NodeProps{Text: noiseLabel}, Events: []string{"activate"}},
			},
		})
	}

	if headerSub != "" {
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "ch_sub",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: headerSub, Tone: "muted"},
		})
	}
	if vm.Loading {
		lbl := vm.LoadingLabel
		if lbl == "" {
			lbl = "正在拉取 Slack 数据…"
		}
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "loading_progress",
			Type:  "progress",
			Props: godeplugin.NodeProps{Tone: "accent", Progress: &godeplugin.ProgressProps{Indeterminate: true, Label: lbl}},
		})
	}
	if vm.Error != "" {
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "err_text",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: vm.Error, Tone: "error"},
		})
	}
	if vm.Notice != "" {
		tone := "accent"
		if vm.NoticeTone == "ok" {
			tone = "success"
		}
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "notice_text",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: vm.Notice, Tone: tone},
		})
	}

	rightChildren = append(rightChildren, godeplugin.Node{
		ID:    "hdr_divider",
		Type:  "divider",
		Props: godeplugin.NodeProps{Divider: &godeplugin.DividerProps{Direction: "horizontal"}},
	})

	if vm.ActiveChannel == nil {
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "empty_msgs",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: "从左侧选择一个频道或私信即可直接聊天；不想看的群聊可点「✕ 隐藏会话」关掉。", Tone: "muted"},
		})
	} else {
		if vm.HasMoreMsgs {
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:     "load_more",
				Type:   "button",
				Props:  godeplugin.NodeProps{Text: "↑ 加载更早消息"},
				Events: []string{"activate"},
			})
		}
		if len(vm.Messages) == 0 {
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:    "empty_channel_msgs",
				Type:  "text",
				Props: godeplugin.NodeProps{Text: "当前会话暂无可见消息。", Tone: "muted"},
			})
		} else {
			var md strings.Builder
			for i, m := range vm.Messages {
				if i >= 25 {
					break
				}
				md.WriteString(fmt.Sprintf("**%s** `%s`\n\n%s", m.Author, m.TimeText, m.Text))
				if len(m.Reactions) > 0 {
					var rs []string
					for _, r := range m.Reactions {
						rs = append(rs, fmt.Sprintf(":%s: %d", r.Name, r.Count))
					}
					md.WriteString("\n\n_" + strings.Join(rs, " · ") + "_")
				}
				if m.ReplyCount > 0 {
					md.WriteString(fmt.Sprintf("  ·  `🧵 %d 条回复`", m.ReplyCount))
				}
				md.WriteString("\n\n---\n\n")
			}
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:    "feed_card",
				Type:  "card",
				Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: fmt.Sprintf("聊天记录（%d 条 · 从旧到新）", len(vm.Messages))}},
				Children: []godeplugin.Node{
					{ID: "feed_md", Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: md.String()}}},
				},
			})

			// Quick action buttons for messages with Threads or hiding noisy recent messages.
			msgBtns := []godeplugin.Node{}
			startIdx := 0
			if len(vm.Messages) > 6 {
				startIdx = len(vm.Messages) - 6
			}
			for i := startIdx; i < len(vm.Messages); i++ {
				m := vm.Messages[i]
				if m.TS == "" {
					continue
				}
				if m.ReplyCount > 0 {
					msgBtns = append(msgBtns, godeplugin.Node{
						ID:     fmt.Sprintf("thread_%d", i),
						Type:   "button",
						Props:  godeplugin.NodeProps{Text: fmt.Sprintf("🧵 %s (%d)", truncateRunes(m.Author, 10), m.ReplyCount)},
						Events: []string{"activate"},
					})
				}
			}
			// Always allow starting a Thread on the latest message or hiding the latest message.
			lastIdx := len(vm.Messages) - 1
			if lastIdx >= 0 && vm.Messages[lastIdx].TS != "" {
				if vm.Messages[lastIdx].ReplyCount == 0 {
					msgBtns = append(msgBtns, godeplugin.Node{
						ID:     fmt.Sprintf("thread_%d", lastIdx),
						Type:   "button",
						Props:  godeplugin.NodeProps{Text: "🧵 回复最新消息 Thread"},
						Events: []string{"activate"},
					})
				}
				msgBtns = append(msgBtns, godeplugin.Node{
					ID:     fmt.Sprintf("hidemsg_%d", lastIdx),
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: "隐藏最新条"},
					Events: []string{"activate"},
				})
			}
			if len(msgBtns) > 0 {
				rightChildren = append(rightChildren, godeplugin.Node{
					ID:       "thread_btn_row",
					Type:     "row",
					Props:    godeplugin.NodeProps{Gap: 6},
					Children: msgBtns,
				})
			}
		}

		if vm.ThreadTS != "" {
			var tmd strings.Builder
			for _, tm := range vm.ThreadMessages {
				tmd.WriteString(fmt.Sprintf("**%s** `%s`\n\n%s\n\n---\n\n", tm.Author, tm.TimeText, tm.Text))
			}
			if tmd.Len() == 0 {
				tmd.WriteString("_正在加载 Thread 或暂无回复…_")
			}
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:    "thread_card",
				Type:  "card",
				Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: fmt.Sprintf("Thread 讨论串（%d 条）", len(vm.ThreadMessages)), Subtitle: vm.ThreadTS}},
				Children: []godeplugin.Node{
					{ID: "thread_md", Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: tmd.String()}}},
					{
						ID:    "thread_reply_row",
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 6},
						Children: []godeplugin.Node{
							{ID: "thread_input", Type: "input", Props: godeplugin.NodeProps{Value: replyDraft, Placeholder: "回复此 Thread…", Grow: 1}, Events: []string{"change"}},
							{ID: "thread_send", Type: "button", Props: godeplugin.NodeProps{Text: "回复"}, Events: []string{"activate"}},
							{ID: "thread_close", Type: "button", Props: godeplugin.NodeProps{Text: "关闭 Thread"}, Events: []string{"activate"}},
						},
					},
				},
			})
		}

		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "composer_row",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "composer_input", Type: "input", Props: godeplugin.NodeProps{Value: draft, Placeholder: "发送消息到 " + truncateRunes(formatChannelDisplay(*vm.ActiveChannel), 24) + "…", Grow: 1}, Events: []string{"change"}},
				{ID: "composer_send", Type: "button", Props: godeplugin.NodeProps{Text: "发送"}, Events: []string{"activate"}},
			},
		})
	}

	rightPane := godeplugin.Node{
		ID:       "right_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 12, Gap: 10},
		Children: rightChildren,
	}

	return &godeplugin.Node{
		ID:   "workspace",
		Type: "split",
		Props: godeplugin.NodeProps{
			Split: &godeplugin.SplitProps{
				Direction: "horizontal",
				Ratio:     0.28,
				MinFirst:  220,
				MinSecond: 380,
			},
		},
		Children: []godeplugin.Node{leftPane, rightPane},
	}
}

// nativeClassicView provides a minimal ui.native/1 fallback for older hosts without ui.widgets/1.
func (s *slackWorkspaceSession) nativeClassicView(vm slackPanelViewModel, draft string) *godeplugin.Node {
	var children []godeplugin.Node
	if !vm.Configured {
		children = append(children, godeplugin.Node{
			ID:    "unconfigured",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: "Slack 尚未配置，请确认本机 Claude Code 已登录或在插件设置配置 Token。", Tone: "warning"},
		})
		return &godeplugin.Node{ID: "workspace", Type: "column", Props: godeplugin.NodeProps{Padding: 12, Gap: 10}, Children: children}
	}

	children = append(children, godeplugin.Node{
		ID:    "toolbar",
		Type:  "row",
		Props: godeplugin.NodeProps{Gap: 8},
		Children: []godeplugin.Node{
			{ID: "mode_label", Type: "text", Props: godeplugin.NodeProps{Text: "Slack · " + vm.BackendLabel, Tone: "accent", Grow: 1}},
			{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "刷新"}, Events: []string{"activate"}},
		},
	})
	if vm.Loading {
		children = append(children, godeplugin.Node{ID: "loading_txt", Type: "text", Props: godeplugin.NodeProps{Text: "⏳ " + vm.LoadingLabel, Tone: "accent"}})
	}
	if vm.Error != "" {
		children = append(children, godeplugin.Node{ID: "err", Type: "text", Props: godeplugin.NodeProps{Text: vm.Error, Tone: "error"}})
	}
	if vm.Notice != "" {
		children = append(children, godeplugin.Node{ID: "notice", Type: "text", Props: godeplugin.NodeProps{Text: vm.Notice, Tone: "accent"}})
	}
	if vm.ActiveChannel != nil {
		children = append(children, godeplugin.Node{
			ID:    "active_title",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: formatChannelDisplay(*vm.ActiveChannel), Tone: "accent"},
		})
		for i, m := range vm.Messages {
			if i >= 12 {
				break
			}
			children = append(children, godeplugin.Node{
				ID:    fmt.Sprintf("msg_%d", i),
				Type:  "text",
				Props: godeplugin.NodeProps{Text: fmt.Sprintf("[%s] %s: %s", m.TimeText, m.Author, truncateRunes(m.Text, 300))},
			})
		}
		children = append(children, godeplugin.Node{
			ID:    "composer_row",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "composer_input", Type: "input", Props: godeplugin.NodeProps{Value: draft, Placeholder: "发送消息…", Grow: 1}, Events: []string{"change"}},
				{ID: "composer_send", Type: "button", Props: godeplugin.NodeProps{Text: "发送"}, Events: []string{"activate"}},
			},
		})
	}
	for i, ch := range vm.Channels {
		if i >= 15 {
			break
		}
		children = append(children, godeplugin.Node{
			ID:     fmt.Sprintf("pick_%d_%s", i, sanitizeSurfaceToken(ch.ID)),
			Type:   "button",
			Props:  godeplugin.NodeProps{Text: formatChannelDisplay(ch)},
			Events: []string{"activate"},
		})
	}
	return &godeplugin.Node{ID: "workspace", Type: "column", Props: godeplugin.NodeProps{Padding: 12, Gap: 10}, Children: children}
}

func (s *slackWorkspaceSession) Event(ctx context.Context, req godeplugin.EventRequest) (godeplugin.EventResult, error) {
	s.handleNativeEvent(ctx, req)

	s.mu.Lock()
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		ver = 1
	} else {
		ver++
	}
	s.viewVersions[req.ViewID] = ver
	delete(s.viewDirty, req.ViewID)
	s.mu.Unlock()
	return godeplugin.EventResult{
		State:       godeplugin.State{StateID: "panel"},
		OpID:        req.OpID,
		Refresh:     "view",
		ViewVersion: ver,
	}, nil
}

func (s *slackWorkspaceSession) handleNativeEvent(ctx context.Context, req godeplugin.EventRequest) {
	switch req.NodeID {
	case "refresh":
		s.plugin.cache.Clear()
		s.mu.Lock()
		activeID := s.activeID
		threadTS := s.threadTS
		s.mu.Unlock()
		s.runAsyncOrSync(ctx, "正在刷新最新 Slack 数据…", activeID, func(bg context.Context) {
			_ = s.reloadChannelsSync(bg, true)
			if activeID != "" {
				_ = s.selectChannelSync(bg, activeID, true)
				if threadTS != "" {
					_ = s.openThreadSync(bg, activeID, threadTS, true)
				}
			}
			s.setNotice("已刷新最新 Slack 数据", "ok")
		})

	case "sb_tabs":
		var payload struct {
			ID    string `json:"id"`
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		tab := strings.TrimSpace(payload.ID)
		if tab == "" {
			tab = strings.TrimSpace(payload.Value)
		}
		if tab != "channels" && tab != "dms" && tab != "search" {
			tab = "channels"
		}
		s.mu.Lock()
		s.tab = tab
		s.filterMode = "default"
		s.mu.Unlock()
		if tab != "search" {
			types := s.channelTypesForTab(tab)
			if cached, ok := s.plugin.cache.GetChannels(types); ok {
				s.applyRawChannels(cached.Channels)
			} else {
				lbl := "正在加载频道列表…"
				if tab == "dms" {
					lbl = "正在加载私信与群聊列表…"
				}
				s.runAsyncOrSync(ctx, lbl, "", func(bg context.Context) {
					_ = s.reloadChannelsSync(bg, false)
				})
			}
		}

	case "filter_select":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.mu.Lock()
		s.filterMode = strings.TrimSpace(payload.Value)
		if s.filterMode == "" {
			s.filterMode = "default"
		}
		s.mu.Unlock()

	case "channel_list":
		var payload struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		if chID := s.resolveChannelIDByListItem(payload.ID); chID != "" {
			s.triggerSelectChannel(ctx, chID, "", false)
		}

	case "hit_list":
		var payload struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		if chID, ts := s.resolveHitByListItem(payload.ID); chID != "" {
			s.triggerSelectChannel(ctx, chID, ts, false)
		}

	case "search_input":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.mu.Lock()
		s.query = payload.Value
		s.mu.Unlock()

	case "search_submit":
		s.mu.Lock()
		q := s.query
		s.mu.Unlock()
		s.triggerSearch(ctx, q, true)

	case "toggle_pin":
		s.mu.Lock()
		chID := s.activeID
		s.mu.Unlock()
		if chID != "" {
			if s.plugin.togglePin(chID) {
				s.setNotice("已置顶到列表顶部", "ok")
			} else {
				s.setNotice("已取消置顶", "info")
			}
		}

	case "move_up", "move_down":
		s.mu.Lock()
		chID := s.activeID
		s.mu.Unlock()
		if chID != "" {
			delta := -1
			lbl := "已上移一位"
			if req.NodeID == "move_down" {
				delta = 1
				lbl = "已下移一位"
			}
			vis := s.visibleChannelsLockedCopy()
			if s.plugin.moveChannelOrder(chID, vis, delta) {
				s.setNotice(lbl, "ok")
			} else {
				s.setNotice("已到达当前列表边界", "info")
			}
		}

	case "hide_channel":
		s.mu.Lock()
		chID := s.activeID
		s.mu.Unlock()
		if chID != "" {
			s.plugin.setChannelHidden(chID, true)
			s.mu.Lock()
			s.activeID = ""
			s.messages = nil
			s.threadTS = ""
			s.threadMessages = nil
			s.mu.Unlock()
			s.setNotice("已隐藏该会话（可在左侧筛选「已隐藏会话」中随时恢复）", "ok")
		}

	case "unhide_channel":
		s.mu.Lock()
		chID := s.activeID
		s.mu.Unlock()
		if chID != "" {
			s.plugin.setChannelHidden(chID, false)
			s.setNotice("已恢复显示该会话", "ok")
		}

	case "close_active":
		s.mu.Lock()
		s.activeID = ""
		s.messages = nil
		s.threadTS = ""
		s.threadMessages = nil
		s.mu.Unlock()
		s.setNotice("已关闭当前会话视图", "info")

	case "toggle_noise":
		if s.plugin.toggleHideJoinNoise() {
			s.setNotice("已开启：自动隐藏加入/退出频道提示", "ok")
		} else {
			s.setNotice("已关闭：显示全部系统加入提示", "info")
		}

	case "load_more":
		s.mu.Lock()
		chID := s.activeID
		cursor := s.nextMsgCursor
		s.mu.Unlock()
		if chID != "" && cursor != "" {
			s.runAsyncOrSync(ctx, "正在加载更早的消息…", chID, func(bg context.Context) {
				page, err := s.plugin.cachedReadChannel(bg, chID, cursor, 20, true)
				if err != nil {
					s.setError("加载更早消息失败: " + err.Error())
					return
				}
				s.mu.Lock()
				s.messages = sortMessagesChronologically(append(s.messages, page.Messages...))
				s.hasMoreMsgs = page.HasMore
				s.nextMsgCursor = page.NextCursor
				s.errMsg = ""
				s.mu.Unlock()
			})
		}

	case "composer_input":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.mu.Lock()
		s.draftText = payload.Value
		s.mu.Unlock()

	case "composer_send":
		s.mu.Lock()
		chID := s.activeID
		text := strings.TrimSpace(s.draftText)
		if text != "" {
			s.draftText = ""
		}
		s.mu.Unlock()
		if chID == "" || text == "" {
			s.setError("请输入要发送的消息内容")
			return
		}
		s.runAsyncOrSync(ctx, "正在发送消息到 Slack…", chID, func(bg context.Context) {
			b := s.plugin.getBackend()
			if b == nil || !b.Configured() {
				s.setError("Slack 尚未配置")
				return
			}
			sent, err := b.SendMessage(bg, chID, "", text)
			if err != nil {
				s.setError("发送失败: " + err.Error())
				return
			}
			s.plugin.markRecent(chID)
			s.plugin.cache.InvalidateChannel(chID)
			s.mu.Lock()
			s.messages = append(s.messages, sent)
			s.mu.Unlock()
			s.setNotice("消息已发送", "ok")
		})

	case "thread_input":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.mu.Lock()
		s.replyDraft = payload.Value
		s.mu.Unlock()

	case "thread_send":
		s.mu.Lock()
		chID := s.activeID
		ts := s.threadTS
		text := strings.TrimSpace(s.replyDraft)
		if text != "" {
			s.replyDraft = ""
		}
		s.mu.Unlock()
		if chID == "" || ts == "" || text == "" {
			s.setError("请输入 Thread 回复内容")
			return
		}
		s.runAsyncOrSync(ctx, "正在发送 Thread 回复…", chID, func(bg context.Context) {
			b := s.plugin.getBackend()
			if b == nil || !b.Configured() {
				s.setError("Slack 尚未配置")
				return
			}
			sent, err := b.SendMessage(bg, chID, ts, text)
			if err != nil {
				s.setError("回复失败: " + err.Error())
				return
			}
			s.plugin.markRecent(chID)
			s.plugin.cache.InvalidateThread(chID, ts)
			s.plugin.cache.InvalidateChannel(chID)
			s.mu.Lock()
			s.threadMessages = append(s.threadMessages, sent)
			s.mu.Unlock()
			s.setNotice("已回复 Thread", "ok")
		})

	case "thread_close":
		s.mu.Lock()
		s.threadTS = ""
		s.threadMessages = nil
		s.mu.Unlock()

	default:
		if strings.HasPrefix(req.NodeID, "thread_") {
			var idx int
			if _, err := fmt.Sscanf(req.NodeID, "thread_%d", &idx); err == nil {
				s.mu.Lock()
				chID := s.activeID
				visMsgs := s.plugin.filterVisibleMessages(chID, s.messages)
				var ts string
				if idx >= 0 && idx < len(visMsgs) {
					ts = visMsgs[idx].TS
				}
				s.mu.Unlock()
				if chID != "" && ts != "" {
					s.runAsyncOrSync(ctx, "正在拉取 Thread 回复…", chID, func(bg context.Context) {
						_ = s.openThreadSync(bg, chID, ts, false)
					})
				}
			}
		} else if strings.HasPrefix(req.NodeID, "hidemsg_") {
			var idx int
			if _, err := fmt.Sscanf(req.NodeID, "hidemsg_%d", &idx); err == nil {
				s.mu.Lock()
				chID := s.activeID
				visMsgs := s.plugin.filterVisibleMessages(chID, s.messages)
				var ts string
				if idx >= 0 && idx < len(visMsgs) {
					ts = visMsgs[idx].TS
				}
				s.mu.Unlock()
				if chID != "" && ts != "" {
					s.plugin.hideMessage(chID, ts)
					s.setNotice("已隐藏该条消息", "info")
				}
			}
		} else if strings.HasPrefix(req.NodeID, "pick_") {
			parts := strings.SplitN(req.NodeID, "_", 3)
			if len(parts) == 3 {
				if chID := s.resolveChannelIDByListItem("ch_" + parts[2]); chID != "" {
					s.triggerSelectChannel(ctx, chID, "", false)
				}
			}
		}
	}
}

func (s *slackWorkspaceSession) resolveChannelIDByListItem(itemID string) string {
	vis := s.visibleChannelsLockedCopy()
	for _, ch := range vis {
		if "ch_"+sanitizeSurfaceToken(ch.ID) == itemID {
			return ch.ID
		}
	}
	return ""
}

func (s *slackWorkspaceSession) resolveHitByListItem(itemID string) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, h := range s.searchHits {
		if fmt.Sprintf("hit_%d_%s", i, sanitizeSurfaceToken(h.ChannelID)) == itemID {
			ts := h.ThreadTS
			if ts == "" {
				ts = h.TS
			}
			return h.ChannelID, ts
		}
	}
	return "", ""
}

func sanitizeSurfaceToken(raw string) string {
	var sb strings.Builder
	for _, r := range raw {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	out := sb.String()
	if out == "" {
		return "item"
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
