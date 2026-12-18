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
	openedAt   time.Time

	mu                sync.Mutex
	closed            bool
	viewVersions      map[string]uint64
	viewDirty         map[string]bool
	stateSeq          uint64
	renderedSeq       uint64
	retryTimer        *time.Timer
	tab               string
	filterMode        string
	query             string
	lastSearchedQuery string
	rawChannels       []Channel
	channelMeta       map[string]Channel
	activeID          string
	pendingID         string
	messages          []Message
	hasMoreMsgs       bool
	nextMsgCursor     string
	threadTS          string
	threadMessages    []Message
	searchHits        []SearchHit
	draftText         string
	replyDraft        string
	loading           bool
	loadingLabel      string
	loadingSeq        uint64
	notice            string
	noticeTone        string
	errMsg            string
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
			s.hasMoreMsgs = false
			s.nextMsgCursor = ""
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

func (p *SlackPlugin) refreshWorkspaceSessions(ctx context.Context) {
	p.workspaceMu.Lock()
	sessions := make([]*slackWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	for _, s := range sessions {
		s.triggerRefreshAll(ctx)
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
		openedAt:     time.Now(),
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
	if s.retryTimer != nil {
		s.retryTimer.Stop()
		s.retryTimer = nil
	}
	s.mu.Unlock()

	s.plugin.workspaceMu.Lock()
	delete(s.plugin.workspaceSessions, s.id)
	s.plugin.workspaceMu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) markViewsDirtyLocked() {
	s.stateSeq++
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	for vid := range s.viewVersions {
		s.viewDirty[vid] = true
	}
}

func (s *slackWorkspaceSession) sendHostInvalidate() {
	s.plugin.mu.RLock()
	srv := s.plugin.server
	hasEv := s.plugin.hasEvents
	s.plugin.mu.RUnlock()
	if srv != nil && hasEv {
		_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Revision: 0, Refresh: "view"})
	}
}

// invalidateHost notifies the Gode host that the panel view needs a fresh render.
// During the initial Open -> View -> hints.attach/postUI window, a background fetch
// may complete right before the host attaches invalidation hints; we schedule a
// single coalesced retry check so an early invalidation can never be silently dropped.
func (s *slackWorkspaceSession) invalidateHost() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	hasRendered := len(s.viewVersions) > 0
	nearStartup := time.Since(s.openedAt) < 800*time.Millisecond
	needRetry := !hasRendered || nearStartup
	if needRetry && s.retryTimer == nil && s.plugin.eventsEnabled() {
		s.retryTimer = time.AfterFunc(160*time.Millisecond, s.retryInvalidateIfPending)
	}
	s.mu.Unlock()

	if hasRendered {
		s.sendHostInvalidate()
	}
}

func (s *slackWorkspaceSession) retryInvalidateIfPending() {
	s.mu.Lock()
	s.retryTimer = nil
	if s.closed {
		s.mu.Unlock()
		return
	}
	hasRendered := len(s.viewVersions) > 0
	pending := s.renderedSeq < s.stateSeq
	if !hasRendered && pending && time.Since(s.openedAt) < 3*time.Second {
		s.retryTimer = time.AfterFunc(180*time.Millisecond, s.retryInvalidateIfPending)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if hasRendered && pending {
		s.sendHostInvalidate()
	}
}

func (s *slackWorkspaceSession) isCurrentSeq(seq uint64) bool {
	if seq == 0 || !s.plugin.eventsEnabled() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.loadingSeq == seq
}

// runAsyncOrSync executes a slow backend operation asynchronously (showing an instant
// native indeterminate progress bar and calling srv.Invalidate on completion) when
// events/1 is negotiated, or synchronously in unit tests without an event stream.
func (s *slackWorkspaceSession) runAsyncOrSync(ctx context.Context, label string, pendingID string, fn func(context.Context, uint64)) {
	if !s.plugin.eventsEnabled() {
		fn(ctx, 0)
		return
	}
	s.mu.Lock()
	s.loading = true
	s.loadingLabel = label
	s.loadingSeq++
	seq := s.loadingSeq
	s.pendingID = pendingID
	s.errMsg = ""
	s.markViewsDirtyLocked()
	s.mu.Unlock()

	s.invalidateHost()

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		fn(bgCtx, seq)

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

func (s *slackWorkspaceSession) inferTabForChannel(channelID string) string {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return ""
	}
	if ch, ok := s.lookupChannelMeta(channelID); ok {
		if ch.Kind == "im" || ch.Kind == "mpim" {
			return "dms"
		}
		if ch.Kind == "public" || ch.Kind == "private" {
			return "channels"
		}
	}
	if strings.HasPrefix(strings.ToUpper(channelID), "D") {
		return "dms"
	}
	return ""
}

func (s *slackWorkspaceSession) alignTabForChannel(channelID string) {
	want := s.inferTabForChannel(channelID)
	if want == "" {
		return
	}
	s.mu.Lock()
	changed := s.tab != want
	if changed {
		s.tab = want
		s.filterMode = "default"
	}
	s.mu.Unlock()
	if changed {
		types := s.channelTypesForTab(want)
		if cached, ok := s.plugin.cache.GetChannels(types); ok {
			s.applyRawChannels(cached.Channels)
		}
	}
}

func (s *slackWorkspaceSession) loadInitial(ctx context.Context, targetCh, targetTS string) {
	b := s.plugin.getBackend()
	if b == nil || !b.Configured() {
		return
	}
	if targetCh != "" {
		if want := s.inferTabForChannel(targetCh); want != "" {
			s.mu.Lock()
			s.tab = want
			s.mu.Unlock()
		}
	}

	tab := s.currentTab()
	types := s.channelTypesForTab(tab)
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

	s.runAsyncOrSync(ctx, "正在连接 Slack 并拉取会话列表…", targetCh, func(bg context.Context, seq uint64) {
		if err := s.reloadChannelsSync(bg, tab, seq, false); err != nil {
			return
		}
		if !s.isCurrentSeq(seq) {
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
			_ = s.selectChannelSync(bg, chID, seq, false)
			if targetTS != "" && s.isCurrentSeq(seq) {
				_ = s.openThreadSync(bg, chID, targetTS, seq, false)
			}
		}
	})
}

func (s *slackWorkspaceSession) triggerRefreshAll(ctx context.Context) {
	s.mu.Lock()
	activeID := s.activeID
	threadTS := s.threadTS
	tab := s.tab
	s.mu.Unlock()
	if tab == "search" {
		tab = "channels"
	}
	s.runAsyncOrSync(ctx, "正在刷新最新 Slack 数据…", activeID, func(bg context.Context, seq uint64) {
		_ = s.reloadChannelsSync(bg, tab, seq, true)
		if activeID != "" && s.isCurrentSeq(seq) {
			_ = s.selectChannelSync(bg, activeID, seq, true)
			if threadTS != "" && s.isCurrentSeq(seq) {
				_ = s.openThreadSync(bg, activeID, threadTS, seq, true)
			}
		}
		if s.isCurrentSeq(seq) {
			s.setNotice("已刷新最新 Slack 数据", "ok")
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

func (s *slackWorkspaceSession) reloadChannelsSync(ctx context.Context, expectedTab string, seq uint64, refresh bool) error {
	tab := expectedTab
	if tab == "" || tab == "search" {
		tab = "channels"
	}
	types := s.channelTypesForTab(tab)
	page, err := s.plugin.cachedRawListChannels(ctx, types, "", 30, refresh)
	if err != nil {
		if s.isCurrentSeq(seq) {
			s.setError("加载会话列表失败: " + err.Error())
		}
		return err
	}
	if !s.isCurrentSeq(seq) {
		return nil
	}
	s.mu.Lock()
	if s.tab == tab {
		s.rawChannels = slices.Clone(page.Channels)
	}
	for _, ch := range page.Channels {
		s.channelMeta[ch.ID] = ch
	}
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
	s.alignTabForChannel(channelID)

	// Fast path: if messages (and optional thread) are already cached and no refresh requested, switch instantly.
	if !refresh {
		if _, ok := s.plugin.cache.GetMessages(channelID); ok {
			if threadTS == "" {
				s.mu.Lock()
				s.loadingSeq++
				s.loading = false
				s.loadingLabel = ""
				s.pendingID = ""
				seq := s.loadingSeq
				s.mu.Unlock()
				_ = s.selectChannelSync(ctx, channelID, seq, false)
				s.mu.Lock()
				s.markViewsDirtyLocked()
				s.mu.Unlock()
				s.invalidateHost()
				return
			}
			if _, tok := s.plugin.cache.GetThread(channelID, threadTS); tok {
				s.mu.Lock()
				s.loadingSeq++
				s.loading = false
				s.loadingLabel = ""
				s.pendingID = ""
				seq := s.loadingSeq
				s.mu.Unlock()
				_ = s.selectChannelSync(ctx, channelID, seq, false)
				_ = s.openThreadSync(ctx, channelID, threadTS, seq, false)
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
		label = fmt.Sprintf("正在拉取 %s 的消息…", truncateRunes(formatChannelDisplay(ch), 24))
	}
	s.runAsyncOrSync(ctx, label, channelID, func(bg context.Context, seq uint64) {
		_ = s.selectChannelSync(bg, channelID, seq, refresh)
		if threadTS != "" && s.isCurrentSeq(seq) {
			_ = s.openThreadSync(bg, channelID, threadTS, seq, refresh)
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

func (s *slackWorkspaceSession) selectChannelSync(ctx context.Context, channelID string, seq uint64, refresh bool) error {
	page, err := s.plugin.cachedReadChannel(ctx, channelID, "", 20, refresh)
	if err != nil {
		if s.isCurrentSeq(seq) {
			s.setError("读取消息失败: " + err.Error())
		}
		return err
	}
	if !s.isCurrentSeq(seq) {
		return nil
	}

	s.mu.Lock()
	ch := s.channelMeta[channelID]
	if ch.ID == "" {
		if cached, ok := s.plugin.cache.LookupChannel(channelID); ok {
			ch = cached
		} else {
			kind := "public"
			if strings.HasPrefix(strings.ToUpper(channelID), "D") {
				kind = "im"
			}
			ch = Channel{ID: channelID, Name: page.ChannelName, Kind: kind}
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
	s.messages = dedupeMessagesChronologically(page.Messages)
	s.hasMoreMsgs = page.HasMore
	s.nextMsgCursor = page.NextCursor
	s.threadTS = ""
	s.threadMessages = nil
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) openThreadSync(ctx context.Context, channelID, threadTS string, seq uint64, refresh bool) error {
	page, err := s.plugin.cachedReadThread(ctx, channelID, threadTS, "", 30, refresh)
	if err != nil {
		if s.isCurrentSeq(seq) {
			s.setError("读取 Thread 失败: " + err.Error())
		}
		return err
	}
	if !s.isCurrentSeq(seq) {
		return nil
	}
	s.mu.Lock()
	if strings.EqualFold(s.activeID, channelID) {
		s.threadTS = threadTS
		s.threadMessages = dedupeMessagesChronologically(page.Messages)
		s.errMsg = ""
	}
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) triggerSearch(ctx context.Context, query string, refresh bool) {
	query = strings.TrimSpace(query)
	s.mu.Lock()
	s.tab = "search"
	s.query = query
	s.lastSearchedQuery = query
	s.mu.Unlock()
	if query == "" {
		s.mu.Lock()
		s.searchHits = nil
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
		return
	}
	s.runAsyncOrSync(ctx, fmt.Sprintf("正在跨频道搜索 %q…", truncateRunes(query, 24)), "", func(bg context.Context, seq uint64) {
		page, err := s.plugin.cachedSearch(bg, query, 15, refresh)
		if err != nil {
			if s.isCurrentSeq(seq) {
				s.setError("搜索失败: " + err.Error())
			}
			return
		}
		if !s.isCurrentSeq(seq) {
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

func (s *slackWorkspaceSession) snapshotViewModel() (slackPanelViewModel, uint64, string, string) {
	b := s.plugin.getBackend()
	configured := b != nil && b.Configured()
	label := "未配置"
	var latencyMs int64
	if b != nil {
		label = b.StatusLabel()
		latencyMs = b.Stats().LastLatency.Milliseconds()
	}

	s.mu.Lock()
	snapSeq := s.stateSeq
	rawCh := slices.Clone(s.rawChannels)
	fm := s.filterMode
	activeID := s.activeID
	activeCh, hasMeta := s.channelMeta[activeID]
	msgs := slices.Clone(s.messages)
	draft := s.draftText
	replyDraft := s.replyDraft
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
	return vm, snapSeq, draft, replyDraft
}

func (s *slackWorkspaceSession) View(ctx context.Context, req godeplugin.ViewRequest) (godeplugin.ViewResult, error) {
	if ctx.Err() != nil {
		return godeplugin.ViewResult{}, ctx.Err()
	}
	vm, snapSeq, draft, replyDraft := s.snapshotViewModel()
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
	if snapSeq > s.renderedSeq {
		s.renderedSeq = snapSeq
	}
	mutatedConcurrently := s.stateSeq > snapSeq
	s.mu.Unlock()

	if mutatedConcurrently {
		s.invalidateHost()
	}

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

// formatMessagesMarkdown builds a Gode-budget-safe markdown block (used for
// thread replies and overflow older-message summaries).
func formatMessagesMarkdown(msgs []Message, activeCh *Channel, isSelfFn func(Message, *Channel) bool, maxBytes, maxLines int) string {
	const maxPerMsgBytes = 2400
	const maxPerMsgLines = 45

	var sb strings.Builder
	linesUsed := 0
	for i, m := range msgs {
		author := strings.TrimSpace(strings.ToValidUTF8(m.Author, ""))
		if author == "" {
			author = "Slack"
		}
		if isSelfFn != nil && isSelfFn(m, activeCh) {
			author = "我 (" + author + ")"
		}
		timeTxt := formatCompactMsgTime(m.TimeText, m.TS)
		body := sanitizeMessageMarkdownBody(renderSlackEmojis(m.Text), maxPerMsgBytes, maxPerMsgLines)
		if body == "" {
			body = "_[附件或富文本消息]_"
		}

		var block strings.Builder
		if timeTxt != "" {
			block.WriteString(fmt.Sprintf("**%s** `%s`\n\n%s", author, timeTxt, body))
		} else {
			block.WriteString(fmt.Sprintf("**%s**\n\n%s", author, body))
		}
		if len(m.Reactions) > 0 {
			rs := make([]string, 0, len(m.Reactions))
			for _, r := range m.Reactions {
				rs = append(rs, formatReactionLabel(r.Name, r.Count))
			}
			block.WriteString("\n\n_" + strings.Join(rs, " · ") + "_")
		}
		if m.ReplyCount > 0 {
			block.WriteString(fmt.Sprintf("  ·  `🧵 %d 条回复`", m.ReplyCount))
		}
		if i < len(msgs)-1 {
			block.WriteString("\n\n---\n\n")
		}

		chunk := block.String()
		chunkLines := strings.Count(chunk, "\n") + 1
		if sb.Len()+len(chunk) > maxBytes || linesUsed+chunkLines > maxLines {
			if sb.Len() > 0 {
				sb.WriteString("\n\n_（其余消息因体积限制已省略）_")
			}
			break
		}
		sb.WriteString(chunk)
		linesUsed += chunkLines
	}
	return sb.String()
}

func sanitizeMessageMarkdownBody(raw string, maxBytes, maxLines int) string {
	s := strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(raw, "\r\n", "\n"), ""))
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	truncated := false
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
	}
	// Guard against wide pipe-heavy log pastes triggering GFM table column/cell limits.
	for i, line := range lines {
		if strings.Count(line, "|") > 12 {
			lines[i] = strings.ReplaceAll(line, "|", "¦")
		}
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxBytes {
		out = truncateUTF8Bytes(out, maxBytes)
		truncated = false
	}
	if truncated {
		out += "\n…（已截断）"
	}
	return out
}

// buildMessageCard renders one interactive native message card with clear
// "我" vs "对方/成员" visual distinction, reaction pills, and per-message actions
// (Thread reply, 1-click emoji reactions, quote-reply, and hide).
func (s *slackWorkspaceSession) buildMessageCard(m Message, idx int, token string, activeCh *Channel, isThreadTarget bool) godeplugin.Node {
	isSelf := s.plugin.isSelfMessage(m, activeCh)
	author := strings.TrimSpace(strings.ToValidUTF8(m.Author, ""))
	if author == "" {
		author = "Slack"
	}
	timeTxt := formatCompactMsgTime(m.TimeText, m.TS)

	roleText := "对方"
	roleTone := "muted"
	headerTone := "default"
	if isSelf {
		roleText = "我"
		roleTone = "accent"
		headerTone = "accent"
	} else if activeCh != nil && (activeCh.Kind == "public" || activeCh.Kind == "private" || activeCh.Kind == "mpim") {
		roleText = "成员"
	}
	if !isSelf && isBotAuthorName(author) {
		roleText = "Bot"
		roleTone = "success"
	}

	authorLine := author
	if timeTxt != "" {
		authorLine = author + " · " + timeTxt
	}

	headerChildren := []godeplugin.Node{
		{ID: "mb_" + token, Type: "badge", Props: godeplugin.NodeProps{Text: roleText, Tone: roleTone}},
		{ID: "ma_" + token, Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(authorLine, 48), Tone: headerTone, Grow: 1}},
	}
	if m.ReplyCount > 0 {
		headerChildren = append(headerChildren, godeplugin.Node{
			ID:    "mr_" + token,
			Type:  "badge",
			Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(fmt.Sprintf("🧵 %d", m.ReplyCount), 32), Tone: "accent"},
		})
	}
	if isThreadTarget {
		headerChildren = append(headerChildren, godeplugin.Node{
			ID:    "mt_" + token,
			Type:  "badge",
			Props: godeplugin.NodeProps{Text: "回复中", Tone: "success"},
		})
	}

	body := sanitizeMessageMarkdownBody(renderSlackEmojis(m.Text), 2400, 45)
	if body == "" {
		body = "_[附件或富文本消息]_"
	}

	cardChildren := []godeplugin.Node{
		{ID: "mh_" + token, Type: "row", Props: godeplugin.NodeProps{Gap: 6}, Children: headerChildren},
		{ID: "md_" + token, Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: body}}},
	}

	if len(m.Reactions) > 0 {
		reactNodes := make([]godeplugin.Node, 0, min(len(m.Reactions), 8))
		for ri, r := range m.Reactions {
			if ri >= 8 {
				break
			}
			rTone := "default"
			if r.Mine {
				rTone = "accent"
			}
			reactNodes = append(reactNodes, godeplugin.Node{
				ID:    fmt.Sprintf("mrx_%s_%d", token, ri),
				Type:  "badge",
				Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(formatReactionLabel(r.Name, r.Count), 32), Tone: rTone},
			})
		}
		cardChildren = append(cardChildren, godeplugin.Node{
			ID:       "mrxrow_" + token,
			Type:     "row",
			Props:    godeplugin.NodeProps{Gap: 4},
			Children: reactNodes,
		})
	}

	// Per-message interactive controls: Thread, 1-click Reactions, Quote, Hide.
	actChildren := make([]godeplugin.Node, 0, 6)
	if m.TS != "" {
		tsTok := sanitizeSurfaceToken(m.TS)
		threadLbl := "🧵 回复"
		if m.ReplyCount > 0 {
			threadLbl = fmt.Sprintf("🧵 %d 条回复", m.ReplyCount)
		}
		actChildren = append(actChildren,
			godeplugin.Node{ID: "thread_ts_" + tsTok, Type: "button", Props: godeplugin.NodeProps{Text: threadLbl}, Events: []string{"activate"}},
			godeplugin.Node{ID: "react_thumbsup_" + tsTok, Type: "button", Props: godeplugin.NodeProps{Text: "👍"}, Events: []string{"activate"}},
			godeplugin.Node{ID: "react_eyes_" + tsTok, Type: "button", Props: godeplugin.NodeProps{Text: "👀"}, Events: []string{"activate"}},
			godeplugin.Node{ID: "react_check_" + tsTok, Type: "button", Props: godeplugin.NodeProps{Text: "✅"}, Events: []string{"activate"}},
			godeplugin.Node{ID: "quote_ts_" + tsTok, Type: "button", Props: godeplugin.NodeProps{Text: "💬 引用"}, Events: []string{"activate"}},
			godeplugin.Node{ID: "hidemsg_ts_" + tsTok, Type: "button", Props: godeplugin.NodeProps{Text: "隐藏"}, Events: []string{"activate"}},
		)
	} else {
		actChildren = append(actChildren,
			godeplugin.Node{ID: fmt.Sprintf("quote_idx_%d", idx), Type: "button", Props: godeplugin.NodeProps{Text: "💬 引用"}, Events: []string{"activate"}},
		)
	}
	cardChildren = append(cardChildren, godeplugin.Node{
		ID:       "mact_" + token,
		Type:     "row",
		Props:    godeplugin.NodeProps{Gap: 4},
		Children: actChildren,
	})

	return godeplugin.Node{
		ID:       "mcard_" + token,
		Type:     "card",
		Props:    godeplugin.NodeProps{Padding: 10, Gap: 6},
		Children: cardChildren,
	}
}

// nativeWidgetsView builds the pure native Gode ui.widgets/1 Slack workbench:
//   - Left pane: tabs + sort/filter + searchable list + pinned current-channel controls + overview
//   - Right vertical split:
//     * Top pane (scrollable): header + progress/notices + interactive per-message cards ("我" vs "对方")
//     * Bottom pane (always sticky & resizable): active Thread reply card + always-visible composer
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

	selectedTab := vm.Tab
	if selectedTab != "channels" && selectedTab != "dms" && selectedTab != "search" {
		selectedTab = "channels"
	}

	// --- Left pane ---
	leftChildren := []godeplugin.Node{
		{
			ID:   "sb_tabs",
			Type: "tabs",
			Props: godeplugin.NodeProps{
				Selected: selectedTab,
				Items: []godeplugin.Option{
					{ID: "channels", Title: "频道"},
					{ID: "dms", Title: "私信"},
					{ID: "search", Title: "搜索"},
				},
			},
			Events: []string{"select"},
		},
	}

	if selectedTab == "search" {
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:    "search_row",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "search_input", Type: "input", Props: godeplugin.NodeProps{Value: vm.Query, Placeholder: "关键词，回车搜索…", Grow: 1}, Events: []string{"change"}},
				{ID: "search_submit", Type: "button", Props: godeplugin.NodeProps{Text: "搜索"}, Events: []string{"activate"}},
			},
		})
		hitItems := make([]godeplugin.ListItem, 0, len(vm.SearchHits))
		seenHitIDs := map[string]bool{}
		for i, h := range vm.SearchHits {
			hitID := fmt.Sprintf("hit_%d_%s", i, sanitizeSurfaceToken(h.ChannelID))
			if seenHitIDs[hitID] {
				continue
			}
			seenHitIDs[hitID] = true
			title := "#" + h.ChannelName
			if h.ChannelName == "" {
				title = h.ChannelID
			}
			if title == "" {
				title = "Slack"
			}
			if h.Author != "" {
				title += " · " + h.Author
			}
			hitItems = append(hitItems, godeplugin.ListItem{
				ID:       hitID,
				Title:    truncateRunes(title, 30),
				Subtitle: truncateRunes(strings.ReplaceAll(renderSlackEmojis(h.Text), "\n", " "), 20),
				Badge:    truncateRunes(h.TimeText, 12),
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
		opts := filterOptionsForTab(selectedTab, vm.HiddenCount)
		selectedFilter := vm.FilterMode
		if !slices.ContainsFunc(opts, func(o godeplugin.Option) bool { return o.ID == selectedFilter }) {
			selectedFilter = opts[0].ID
		}
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:     "filter_select",
			Type:   "select",
			Props:  godeplugin.NodeProps{Label: "排序与筛选", Value: selectedFilter, Options: opts},
			Events: []string{"change"},
		})

		listItems := make([]godeplugin.ListItem, 0, len(vm.Channels))
		seenItemIDs := map[string]bool{}
		selectedID := ""
		targetSelected := vm.PendingID
		if targetSelected == "" && vm.ActiveChannel != nil {
			targetSelected = vm.ActiveChannel.ID
		}
		for _, ch := range vm.Channels {
			itemID := "ch_" + sanitizeSurfaceToken(ch.ID)
			if seenItemIDs[itemID] {
				continue
			}
			seenItemIDs[itemID] = true
			title := truncateRunes(formatChannelDisplay(ch), 32)
			if strings.TrimSpace(title) == "" {
				title = ch.ID
			}
			if strings.TrimSpace(title) == "" {
				title = "未命名会话"
			}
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
				Title:    title,
				Subtitle: shortChannelTime(ch),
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

		// Always-visible active-conversation management card in the left pane.
		if vm.ActiveChannel != nil {
			pinLabel := "★ 置顶"
			if vm.ActiveChannel.Pinned {
				pinLabel = "取消置顶"
			}
			hideID := "hide_channel"
			hideLabel := "✕ 隐藏"
			if vm.FilterMode == "hidden" || s.plugin.isHidden(*vm.ActiveChannel) {
				hideID = "unhide_channel"
				hideLabel = "↩ 恢复"
			}
			noiseLabel := "过滤加入提示: 开"
			if !vm.HideJoinNoise {
				noiseLabel = "过滤加入提示: 关"
			}
			leftChildren = append(leftChildren, godeplugin.Node{
				ID:   "active_ctrl_card",
				Type: "card",
				Props: godeplugin.NodeProps{
					Padding: 10,
					Gap:     6,
					Card: &godeplugin.CardProps{
						Title:    "当前会话管理",
						Subtitle: truncateUTF8Bytes(formatChannelDisplay(*vm.ActiveChannel), 120),
					},
				},
				Children: []godeplugin.Node{
					{
						ID:    "ch_manage_row",
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 5},
						Children: []godeplugin.Node{
							{ID: "toggle_pin", Type: "button", Props: godeplugin.NodeProps{Text: pinLabel}, Events: []string{"activate"}},
							{ID: "move_up", Type: "button", Props: godeplugin.NodeProps{Text: "↑ 上移"}, Events: []string{"activate"}},
							{ID: "move_down", Type: "button", Props: godeplugin.NodeProps{Text: "↓ 下移"}, Events: []string{"activate"}},
							{ID: hideID, Type: "button", Props: godeplugin.NodeProps{Text: hideLabel}, Events: []string{"activate"}},
							{ID: "close_active", Type: "button", Props: godeplugin.NodeProps{Text: "关闭"}, Events: []string{"activate"}},
							{ID: "toggle_noise", Type: "button", Props: godeplugin.NodeProps{Text: noiseLabel}, Events: []string{"activate"}},
						},
					},
				},
			})
		}

		// Overview & hidden-conversations quick jump.
		summaryText := fmt.Sprintf("显示 %d 个会话", len(listItems))
		if vm.HiddenCount > 0 {
			summaryText += fmt.Sprintf(" · 隐藏 %d 个", vm.HiddenCount)
		}
		if vm.LastLatencyMs > 0 {
			summaryText += fmt.Sprintf(" · %dms", vm.LastLatencyMs)
		}
		statusCardChildren := []godeplugin.Node{
			{ID: "left_summary_txt", Type: "text", Props: godeplugin.NodeProps{Text: summaryText, Tone: "muted"}},
		}
		if selectedFilter == "hidden" {
			statusCardChildren = append(statusCardChildren, godeplugin.Node{
				ID:     "show_default_filter",
				Type:   "button",
				Props:  godeplugin.NodeProps{Text: "↩ 返回正常会话列表"},
				Events: []string{"activate"},
			})
		} else if vm.HiddenCount > 0 {
			statusCardChildren = append(statusCardChildren, godeplugin.Node{
				ID:     "show_hidden_filter",
				Type:   "button",
				Props:  godeplugin.NodeProps{Text: fmt.Sprintf("管理已隐藏会话 (%d)", vm.HiddenCount)},
				Events: []string{"activate"},
			})
		}
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:       "left_status_card",
			Type:     "card",
			Props:    godeplugin.NodeProps{Padding: 10, Gap: 6, Card: &godeplugin.CardProps{Title: "工作台概览"}},
			Children: statusCardChildren,
		})
	}

	leftPane := godeplugin.Node{
		ID:       "left_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 8, Gap: 8},
		Children: leftChildren,
	}

	// --- Right top pane: scrollable header + interactive message cards ---
	chatChildren := []godeplugin.Node{}
	headerTitle := "选择一个 Slack 会话开始聊天"
	headerSub := ""
	if vm.ActiveChannel != nil {
		headerTitle = formatChannelDisplay(*vm.ActiveChannel)
		if vm.ActiveChannel.Topic != "" {
			headerSub = truncateRunes(renderSlackEmojis(vm.ActiveChannel.Topic), 120)
		} else if vm.ActiveChannel.Purpose != "" {
			headerSub = truncateRunes(renderSlackEmojis(vm.ActiveChannel.Purpose), 120)
		} else if vm.LastLatencyMs > 0 {
			headerSub = fmt.Sprintf("会话 ID: %s · 最近同步 %dms", vm.ActiveChannel.ID, vm.LastLatencyMs)
		} else {
			headerSub = "会话 ID: " + vm.ActiveChannel.ID
		}
	}

	badgeText := truncateUTF8Bytes(vm.BackendLabel, 56)
	if badgeText == "" {
		badgeText = "Slack"
	}
	chatChildren = append(chatChildren, godeplugin.Node{
		ID:    "right_toolbar",
		Type:  "row",
		Props: godeplugin.NodeProps{Gap: 8},
		Children: []godeplugin.Node{
			{ID: "ch_title", Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(headerTitle, 48), Tone: "accent", Grow: 1}},
			{ID: "mode_badge", Type: "badge", Props: godeplugin.NodeProps{Text: badgeText, Tone: "success"}},
			{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "刷新"}, Events: []string{"activate"}},
		},
	})

	if headerSub != "" {
		chatChildren = append(chatChildren, godeplugin.Node{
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
		chatChildren = append(chatChildren, godeplugin.Node{
			ID:    "loading_progress",
			Type:  "progress",
			Props: godeplugin.NodeProps{Tone: "accent", Progress: &godeplugin.ProgressProps{Indeterminate: true, Label: truncateUTF8Bytes(lbl, 220)}},
		})
	}
	if vm.Error != "" {
		chatChildren = append(chatChildren, godeplugin.Node{
			ID:    "err_text",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: truncateRunes(vm.Error, 300), Tone: "error"},
		})
	}
	if vm.Notice != "" {
		tone := "accent"
		if vm.NoticeTone == "ok" {
			tone = "success"
		}
		chatChildren = append(chatChildren, godeplugin.Node{
			ID:    "notice_text",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: truncateRunes(vm.Notice, 200), Tone: tone},
		})
	}

	chatChildren = append(chatChildren, godeplugin.Node{
		ID:    "hdr_divider",
		Type:  "divider",
		Props: godeplugin.NodeProps{Divider: &godeplugin.DividerProps{Direction: "horizontal"}},
	})

	if vm.ActiveChannel == nil {
		chatChildren = append(chatChildren, godeplugin.Node{
			ID:    "empty_msgs",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: "从左侧选择一个频道或私信即可直接聊天；每条消息均支持 Thread 回复、点赞回应、引用与单独隐藏。", Tone: "muted"},
		})
	} else {
		if vm.HasMoreMsgs {
			chatChildren = append(chatChildren, godeplugin.Node{
				ID:     "load_more",
				Type:   "button",
				Props:  godeplugin.NodeProps{Text: "↑ 加载更早消息"},
				Events: []string{"activate"},
			})
		}
		if len(vm.Messages) == 0 {
			emptyText := "当前会话暂无可见消息。"
			if vm.Loading {
				emptyText = "正在拉取该会话的消息记录…"
			}
			chatChildren = append(chatChildren, godeplugin.Node{
				ID:    "empty_channel_msgs",
				Type:  "text",
				Props: godeplugin.NodeProps{Text: emptyText, Tone: "muted"},
			})
		} else {
			// Render up to the newest 30 messages as individual interactive cards,
			// and summarize any earlier loaded messages in a compact top card so
			// total node count stays safely under MaxViewNodes (2000).
			const maxInteractiveCards = 30
			cardStart := 0
			if len(vm.Messages) > maxInteractiveCards {
				cardStart = len(vm.Messages) - maxInteractiveCards
				older := vm.Messages[:cardStart]
				olderMD := formatMessagesMarkdown(older, vm.ActiveChannel, s.plugin.isSelfMessage, 50<<10, 500)
				chatChildren = append(chatChildren, godeplugin.Node{
					ID:    "older_msgs_card",
					Type:  "card",
					Props: godeplugin.NodeProps{Padding: 10, Gap: 6, Card: &godeplugin.CardProps{Title: fmt.Sprintf("更早历史消息（%d 条）", len(older))}},
					Children: []godeplugin.Node{
						{ID: "older_msgs_md", Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: olderMD}}},
					},
				})
			}
			seenTokens := map[string]bool{}
			for i := cardStart; i < len(vm.Messages); i++ {
				m := vm.Messages[i]
				tok := fmt.Sprintf("i%d", i)
				if m.TS != "" {
					cand := sanitizeSurfaceToken(m.TS)
					if !seenTokens[cand] {
						tok = cand
					}
				}
				seenTokens[tok] = true
				isThreadTarget := vm.ThreadTS != "" && m.TS == vm.ThreadTS
				chatChildren = append(chatChildren, s.buildMessageCard(m, i, tok, vm.ActiveChannel, isThreadTarget))
			}
		}
	}

	chatPane := godeplugin.Node{
		ID:       "chat_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 10, Gap: 8},
		Children: chatChildren,
	}

	// --- Right bottom pane: ALWAYS STICKY composer + optional active Thread drawer ---
	composerChildren := []godeplugin.Node{}
	if vm.ActiveChannel == nil {
		composerChildren = append(composerChildren, godeplugin.Node{
			ID:    "composer_hint",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: "选择会话后即可在此直接发送消息或回复 Thread。", Tone: "muted"},
		})
	} else {
		if vm.ThreadTS != "" {
			tmd := formatMessagesMarkdown(vm.ThreadMessages, vm.ActiveChannel, s.plugin.isSelfMessage, 50<<10, 500)
			if tmd == "" {
				tmd = "_正在加载 Thread 或暂无回复…_"
			}
			composerChildren = append(composerChildren, godeplugin.Node{
				ID:   "thread_card",
				Type: "card",
				Props: godeplugin.NodeProps{
					Padding: 10,
					Gap:     6,
					Card: &godeplugin.CardProps{
						Title:    truncateUTF8Bytes(fmt.Sprintf("🧵 Thread 讨论串（%d 条）", len(vm.ThreadMessages)), 400),
						Subtitle: truncateUTF8Bytes(vm.ThreadTS, 400),
					},
				},
				Children: []godeplugin.Node{
					{ID: "thread_md", Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: tmd}}},
					{
						ID:    "thread_reply_row",
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 6},
						Children: []godeplugin.Node{
							{ID: "thread_input", Type: "input", Props: godeplugin.NodeProps{Value: replyDraft, Placeholder: "回复此 Thread…", Grow: 1}, Events: []string{"change"}},
							{ID: "thread_send", Type: "button", Props: godeplugin.NodeProps{Text: "回复 Thread"}, Events: []string{"activate"}},
							{ID: "thread_close", Type: "button", Props: godeplugin.NodeProps{Text: "关闭 Thread"}, Events: []string{"activate"}},
						},
					},
				},
			})
		}

		metaRowChildren := []godeplugin.Node{
			{ID: "composer_target", Type: "text", Props: godeplugin.NodeProps{Text: "发送到 " + truncateRunes(formatChannelDisplay(*vm.ActiveChannel), 32), Tone: "muted", Grow: 1}},
		}
		if strings.TrimSpace(draft) != "" {
			metaRowChildren = append(metaRowChildren, godeplugin.Node{
				ID: "clear_draft", Type: "button", Props: godeplugin.NodeProps{Text: "清空草稿"}, Events: []string{"activate"},
			})
		}
		metaRowChildren = append(metaRowChildren, godeplugin.Node{
			ID: "refresh_bottom", Type: "button", Props: godeplugin.NodeProps{Text: "↻ 拉取最新"}, Events: []string{"activate"},
		})
		composerChildren = append(composerChildren,
			godeplugin.Node{
				ID:       "composer_meta_row",
				Type:     "row",
				Props:    godeplugin.NodeProps{Gap: 6},
				Children: metaRowChildren,
			},
			godeplugin.Node{
				ID:    "composer_row",
				Type:  "row",
				Props: godeplugin.NodeProps{Gap: 6},
				Children: []godeplugin.Node{
					{ID: "composer_input", Type: "input", Props: godeplugin.NodeProps{Value: draft, Placeholder: "输入消息，点「发送」发出（可点上方消息「💬 引用」）…", Grow: 1}, Events: []string{"change"}},
					{ID: "composer_send", Type: "button", Props: godeplugin.NodeProps{Text: "发送"}, Events: []string{"activate"}},
				},
			},
		)
	}

	composerPane := godeplugin.Node{
		ID:       "composer_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 8, Gap: 6},
		Children: composerChildren,
	}

	splitRatio := float32(0.80)
	minBottom := float32(108)
	if vm.ThreadTS != "" {
		splitRatio = 0.58
		minBottom = 180
	}
	rightSplit := godeplugin.Node{
		ID:   "right_split",
		Type: "split",
		Props: godeplugin.NodeProps{
			Split: &godeplugin.SplitProps{
				Direction: "vertical",
				Ratio:     splitRatio,
				MinFirst:  200,
				MinSecond: minBottom,
			},
		},
		Children: []godeplugin.Node{chatPane, composerPane},
	}

	return &godeplugin.Node{
		ID:   "workspace",
		Type: "split",
		Props: godeplugin.NodeProps{
			Split: &godeplugin.SplitProps{
				Direction: "horizontal",
				Ratio:     0.28,
				MinFirst:  240,
				MinSecond: 420,
			},
		},
		Children: []godeplugin.Node{leftPane, rightSplit},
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
		start := 0
		if len(vm.Messages) > 12 {
			start = len(vm.Messages) - 12
		}
		for i, m := range vm.Messages[start:] {
			prefix := m.Author
			if s.plugin.isSelfMessage(m, vm.ActiveChannel) {
				prefix = "我(" + m.Author + ")"
			}
			children = append(children, godeplugin.Node{
				ID:    fmt.Sprintf("msg_%d", i),
				Type:  "text",
				Props: godeplugin.NodeProps{Text: fmt.Sprintf("[%s] %s: %s", formatCompactMsgTime(m.TimeText, m.TS), prefix, truncateRunes(renderSlackEmojis(m.Text), 300))},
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
	needsRefresh := s.handleNativeEvent(ctx, req)

	s.mu.Lock()
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		ver = 1
	}
	if !needsRefresh {
		s.mu.Unlock()
		return godeplugin.EventResult{
			State:       godeplugin.State{StateID: "panel"},
			OpID:        req.OpID,
			Refresh:     "none",
			ViewVersion: ver,
		}, nil
	}
	ver++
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

// handleNativeEvent processes a native surface event and returns true if the
// view tree should be re-rendered immediately (Refresh: "view"), or false for
// pure local draft updates (Refresh: "none") that avoid redundant View RPCs.
func (s *slackWorkspaceSession) handleNativeEvent(ctx context.Context, req godeplugin.EventRequest) bool {
	switch req.NodeID {
	case "refresh", "refresh_bottom":
		s.plugin.cache.Clear()
		s.triggerRefreshAll(ctx)
		return true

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
				s.mu.Lock()
				s.rawChannels = nil
				s.mu.Unlock()
				lbl := "正在加载频道列表…"
				if tab == "dms" {
					lbl = "正在加载私信与群聊列表…"
				}
				s.runAsyncOrSync(ctx, lbl, "", func(bg context.Context, seq uint64) {
					_ = s.reloadChannelsSync(bg, tab, seq, false)
				})
			}
		}
		return true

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
		return true

	case "show_hidden_filter":
		s.mu.Lock()
		s.filterMode = "hidden"
		s.mu.Unlock()
		return true

	case "show_default_filter":
		s.mu.Lock()
		s.filterMode = "default"
		s.mu.Unlock()
		return true

	case "channel_list":
		var payload struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		if chID := s.resolveChannelIDByListItem(payload.ID); chID != "" {
			s.triggerSelectChannel(ctx, chID, "", false)
		}
		return true

	case "hit_list":
		var payload struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		if chID, ts := s.resolveHitByListItem(payload.ID); chID != "" {
			s.triggerSelectChannel(ctx, chID, ts, false)
		}
		return true

	case "search_input":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		q := strings.TrimSpace(payload.Value)
		s.mu.Lock()
		s.query = payload.Value
		alreadySearched := q == s.lastSearchedQuery
		s.mu.Unlock()
		if q != "" && !alreadySearched {
			s.triggerSearch(ctx, q, false)
			return true
		}
		return false

	case "search_submit":
		s.mu.Lock()
		q := strings.TrimSpace(s.query)
		alreadyLoadingSame := s.loading && q != "" && q == s.lastSearchedQuery
		s.mu.Unlock()
		if alreadyLoadingSame {
			return false
		}
		s.triggerSearch(ctx, q, true)
		return true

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
		return true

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
		return true

	case "hide_channel":
		s.mu.Lock()
		chID := s.activeID
		s.mu.Unlock()
		if chID != "" {
			s.plugin.setChannelHidden(chID, true)
			s.mu.Lock()
			s.activeID = ""
			s.messages = nil
			s.hasMoreMsgs = false
			s.nextMsgCursor = ""
			s.threadTS = ""
			s.threadMessages = nil
			s.mu.Unlock()
			s.setNotice("已隐藏该会话（可在左侧「管理已隐藏会话」随时恢复）", "ok")
		}
		return true

	case "unhide_channel":
		s.mu.Lock()
		chID := s.activeID
		s.mu.Unlock()
		if chID != "" {
			s.plugin.setChannelHidden(chID, false)
			s.setNotice("已恢复显示该会话", "ok")
		}
		return true

	case "close_active":
		s.mu.Lock()
		s.activeID = ""
		s.messages = nil
		s.hasMoreMsgs = false
		s.nextMsgCursor = ""
		s.threadTS = ""
		s.threadMessages = nil
		s.mu.Unlock()
		s.setNotice("已关闭当前会话视图", "info")
		return true

	case "toggle_noise":
		if s.plugin.toggleHideJoinNoise() {
			s.setNotice("已开启：自动隐藏加入/退出频道提示", "ok")
		} else {
			s.setNotice("已关闭：显示全部系统加入提示", "info")
		}
		return true

	case "load_more":
		s.mu.Lock()
		chID := s.activeID
		cursor := s.nextMsgCursor
		s.mu.Unlock()
		if chID != "" && cursor != "" {
			s.runAsyncOrSync(ctx, "正在加载更早的消息…", chID, func(bg context.Context, seq uint64) {
				page, err := s.plugin.cachedReadChannel(bg, chID, cursor, 20, true)
				if err != nil {
					if s.isCurrentSeq(seq) {
						s.setError("加载更早消息失败: " + err.Error())
					}
					return
				}
				if !s.isCurrentSeq(seq) {
					return
				}
				s.mu.Lock()
				if strings.EqualFold(s.activeID, chID) {
					s.messages = dedupeMessagesChronologically(append(s.messages, page.Messages...))
					s.hasMoreMsgs = page.HasMore
					s.nextMsgCursor = page.NextCursor
					s.errMsg = ""
				}
				s.mu.Unlock()
			})
		}
		return true

	case "clear_draft":
		s.mu.Lock()
		s.draftText = ""
		s.mu.Unlock()
		return true

	case "composer_input":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.mu.Lock()
		s.draftText = payload.Value
		s.mu.Unlock()
		return false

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
			return true
		}
		s.runAsyncOrSync(ctx, "正在发送消息到 Slack…", chID, func(bg context.Context, seq uint64) {
			b := s.plugin.getBackend()
			if b == nil || !b.Configured() {
				s.restoreDraftOnError(text)
				s.setError("Slack 尚未配置")
				return
			}
			sent, err := b.SendMessage(bg, chID, "", text)
			if err != nil {
				s.restoreDraftOnError(text)
				s.setError("发送失败: " + err.Error())
				return
			}
			s.plugin.markRecent(chID)
			s.plugin.cache.InvalidateChannel(chID)
			s.mu.Lock()
			if strings.EqualFold(s.activeID, chID) {
				s.messages = dedupeMessagesChronologically(append(s.messages, sent))
			}
			s.mu.Unlock()
			s.setNotice("消息已发送", "ok")
		})
		return true

	case "thread_input":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.mu.Lock()
		s.replyDraft = payload.Value
		s.mu.Unlock()
		return false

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
			return true
		}
		s.runAsyncOrSync(ctx, "正在发送 Thread 回复…", chID, func(bg context.Context, seq uint64) {
			b := s.plugin.getBackend()
			if b == nil || !b.Configured() {
				s.restoreReplyDraftOnError(text)
				s.setError("Slack 尚未配置")
				return
			}
			sent, err := b.SendMessage(bg, chID, ts, text)
			if err != nil {
				s.restoreReplyDraftOnError(text)
				s.setError("回复失败: " + err.Error())
				return
			}
			s.plugin.markRecent(chID)
			s.plugin.cache.InvalidateThread(chID, ts)
			s.plugin.cache.InvalidateChannel(chID)
			s.mu.Lock()
			if strings.EqualFold(s.activeID, chID) && s.threadTS == ts {
				s.threadMessages = dedupeMessagesChronologically(append(s.threadMessages, sent))
				for i := range s.messages {
					if s.messages[i].TS == ts {
						s.messages[i].ReplyCount++
						break
					}
				}
			}
			s.mu.Unlock()
			s.setNotice("已回复 Thread", "ok")
		})
		return true

	case "thread_close":
		s.mu.Lock()
		s.threadTS = ""
		s.threadMessages = nil
		s.replyDraft = ""
		s.mu.Unlock()
		return true

	default:
		switch {
		case strings.HasPrefix(req.NodeID, "thread_ts_"):
			tsTok := strings.TrimPrefix(req.NodeID, "thread_ts_")
			s.mu.Lock()
			chID := s.activeID
			ts := s.resolveMessageTSLocked(tsTok)
			s.mu.Unlock()
			if chID != "" && ts != "" {
				s.runAsyncOrSync(ctx, "正在拉取 Thread 回复…", chID, func(bg context.Context, seq uint64) {
					_ = s.openThreadSync(bg, chID, ts, seq, false)
				})
			}
			return true

		case strings.HasPrefix(req.NodeID, "thread_"):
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
					s.runAsyncOrSync(ctx, "正在拉取 Thread 回复…", chID, func(bg context.Context, seq uint64) {
						_ = s.openThreadSync(bg, chID, ts, seq, false)
					})
				}
			}
			return true

		case strings.HasPrefix(req.NodeID, "react_thumbsup_"),
			strings.HasPrefix(req.NodeID, "react_eyes_"),
			strings.HasPrefix(req.NodeID, "react_check_"):
			emoji, tsTok := parseReactionButtonID(req.NodeID)
			s.mu.Lock()
			chID := s.activeID
			ts := s.resolveMessageTSLocked(tsTok)
			s.mu.Unlock()
			if chID != "" && ts != "" && emoji != "" {
				s.triggerAddReaction(ctx, chID, ts, emoji)
			}
			return true

		case strings.HasPrefix(req.NodeID, "quote_ts_"):
			tsTok := strings.TrimPrefix(req.NodeID, "quote_ts_")
			s.mu.Lock()
			if msg, ok := s.findMessageByTokenLocked(tsTok); ok {
				s.appendQuoteToDraftLocked(msg)
			}
			s.mu.Unlock()
			s.setNotice("已将引用内容填入底部输入框", "info")
			return true

		case strings.HasPrefix(req.NodeID, "quote_idx_"):
			var idx int
			if _, err := fmt.Sscanf(req.NodeID, "quote_idx_%d", &idx); err == nil {
				s.mu.Lock()
				visMsgs := s.plugin.filterVisibleMessages(s.activeID, s.messages)
				if idx >= 0 && idx < len(visMsgs) {
					s.appendQuoteToDraftLocked(visMsgs[idx])
				}
				s.mu.Unlock()
				s.setNotice("已将引用内容填入底部输入框", "info")
			}
			return true

		case strings.HasPrefix(req.NodeID, "hidemsg_ts_"):
			tsTok := strings.TrimPrefix(req.NodeID, "hidemsg_ts_")
			s.mu.Lock()
			chID := s.activeID
			ts := s.resolveMessageTSLocked(tsTok)
			s.mu.Unlock()
			if chID != "" && ts != "" {
				s.plugin.hideMessage(chID, ts)
				s.setNotice("已隐藏该条消息", "info")
			}
			return true

		case strings.HasPrefix(req.NodeID, "hidemsg_"):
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
			return true

		case strings.HasPrefix(req.NodeID, "pick_"):
			parts := strings.SplitN(req.NodeID, "_", 3)
			if len(parts) == 3 {
				if chID := s.resolveChannelIDByListItem("ch_" + parts[2]); chID != "" {
					s.triggerSelectChannel(ctx, chID, "", false)
				}
			}
			return true
		}
	}
	return true
}

func parseReactionButtonID(nodeID string) (emoji, tsTok string) {
	switch {
	case strings.HasPrefix(nodeID, "react_thumbsup_"):
		return "thumbsup", strings.TrimPrefix(nodeID, "react_thumbsup_")
	case strings.HasPrefix(nodeID, "react_eyes_"):
		return "eyes", strings.TrimPrefix(nodeID, "react_eyes_")
	case strings.HasPrefix(nodeID, "react_check_"):
		return "white_check_mark", strings.TrimPrefix(nodeID, "react_check_")
	default:
		return "", ""
	}
}

func (s *slackWorkspaceSession) triggerAddReaction(ctx context.Context, chID, ts, emoji string) {
	lbl := fmt.Sprintf("正在添加表情回应 %s…", formatReactionLabel(emoji, 1))
	s.runAsyncOrSync(ctx, lbl, chID, func(bg context.Context, seq uint64) {
		b := s.plugin.getBackend()
		if b == nil || !b.Configured() {
			s.setError("Slack 尚未配置")
			return
		}
		if err := b.AddReaction(bg, chID, ts, emoji); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "already_reacted") {
				s.setNotice("你已经添加过该表情回应", "info")
				return
			}
			s.setError("添加回应失败: " + err.Error())
			return
		}
		s.plugin.cache.InvalidateChannel(chID)
		s.mu.Lock()
		if strings.EqualFold(s.activeID, chID) {
			for i := range s.messages {
				if s.messages[i].TS == ts {
					found := false
					for ri := range s.messages[i].Reactions {
						if strings.EqualFold(s.messages[i].Reactions[ri].Name, emoji) {
							s.messages[i].Reactions[ri].Count++
							s.messages[i].Reactions[ri].Mine = true
							found = true
							break
						}
					}
					if !found {
						s.messages[i].Reactions = append(s.messages[i].Reactions, Reaction{Name: emoji, Count: 1, Mine: true})
					}
					break
				}
			}
		}
		s.mu.Unlock()
		s.setNotice("已回应 "+formatReactionLabel(emoji, 1), "ok")
	})
}

func (s *slackWorkspaceSession) resolveMessageTSLocked(tsTok string) string {
	for _, m := range s.messages {
		if m.TS != "" && sanitizeSurfaceToken(m.TS) == tsTok {
			return m.TS
		}
	}
	return ""
}

func (s *slackWorkspaceSession) findMessageByTokenLocked(tsTok string) (Message, bool) {
	for _, m := range s.messages {
		if m.TS != "" && sanitizeSurfaceToken(m.TS) == tsTok {
			return m, true
		}
	}
	return Message{}, false
}

func (s *slackWorkspaceSession) appendQuoteToDraftLocked(m Message) {
	snippet := truncateRunes(strings.ReplaceAll(renderSlackEmojis(m.Text), "\n", " "), 80)
	if snippet == "" {
		snippet = "[消息]"
	}
	quote := fmt.Sprintf("> %s: %s\n", strings.TrimSpace(m.Author), snippet)
	if strings.TrimSpace(s.draftText) == "" {
		s.draftText = quote
	} else {
		s.draftText = quote + s.draftText
	}
}

func (s *slackWorkspaceSession) restoreDraftOnError(text string) {
	s.mu.Lock()
	if strings.TrimSpace(s.draftText) == "" {
		s.draftText = text
	}
	s.mu.Unlock()
}

func (s *slackWorkspaceSession) restoreReplyDraftOnError(text string) {
	s.mu.Lock()
	if strings.TrimSpace(s.replyDraft) == "" {
		s.replyDraft = text
	}
	s.mu.Unlock()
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
