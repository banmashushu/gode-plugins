package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type slackPanelViewModel struct {
	Configured     bool        `json:"configured"`
	BackendMode    string      `json:"backendMode"`
	BackendLabel   string      `json:"backendLabel"`
	Tab            string      `json:"tab"` // "channels" | "dms" | "search"
	Query          string      `json:"query"`
	Channels       []Channel   `json:"channels"`
	OpenTabs       []Channel   `json:"openTabs"`
	ActiveChannel  *Channel    `json:"activeChannel,omitempty"`
	Messages       []Message   `json:"messages"`
	HasMoreMsgs    bool        `json:"hasMoreMsgs,omitempty"`
	NextMsgCursor  string      `json:"nextMsgCursor,omitempty"`
	ThreadTS       string      `json:"threadTs,omitempty"`
	ThreadMessages []Message   `json:"threadMessages,omitempty"`
	SearchHits     []SearchHit `json:"searchHits,omitempty"`
	Notice         string      `json:"notice,omitempty"`
	NoticeTone     string      `json:"noticeTone,omitempty"`
	Error          string      `json:"error,omitempty"`
	LastLatencyMs  int64       `json:"lastLatencyMs,omitempty"`
}

type slackWebMessage struct {
	Op        string `json:"op"`
	Tab       string `json:"tab,omitempty"`
	ChannelID string `json:"channelId,omitempty"`
	ThreadTS  string `json:"threadTs,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	Query     string `json:"query,omitempty"`
	Text      string `json:"text,omitempty"`
	Emoji     string `json:"emoji,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
}

type slackWorkspaceSession struct {
	plugin     *SlackPlugin
	id         string
	renderer   string
	hasWidgets bool

	mu             sync.Mutex
	version        uint64
	tab            string
	query          string
	channels       []Channel
	openTabIDs     []string
	channelMeta    map[string]Channel
	activeID       string
	messages       []Message
	hasMoreMsgs    bool
	nextMsgCursor  string
	threadTS       string
	threadMessages []Message
	searchHits     []SearchHit
	draftText      string
	replyDraft     string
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
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	for _, s := range sessions {
		_ = s.selectChannel(ctx, channelID, false)
		if threadTS != "" {
			_ = s.openThread(ctx, channelID, threadTS, false)
		}
		if srv != nil {
			_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Refresh: "view"})
		}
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

	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	for _, s := range sessions {
		s.runSearch(ctx, query, false)
		if srv != nil {
			_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Refresh: "view"})
		}
	}
}

func (p *SlackPlugin) invalidateWorkspaceSessions() {
	p.workspaceMu.Lock()
	sessions := make([]*slackWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	if srv == nil {
		return
	}
	for _, s := range sessions {
		_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Refresh: "view"})
	}
}

// Open implements godeplugin.Provider for the Slack Workspace panel.
func (p *SlackPlugin) Open(ctx context.Context, req godeplugin.OpenRequest, source godeplugin.Snapshot) (godeplugin.Session, godeplugin.State, error) {
	if ctx.Err() != nil {
		return nil, godeplugin.State{}, ctx.Err()
	}
	if req.Mode != "panel" || req.ProviderID != slackWorkspacePanel || req.Source != nil || source != nil {
		return nil, godeplugin.State{}, &godeplugin.RPCError{Code: godeplugin.CodeUnsupported, Message: "不支持的面板入口"}
	}

	s := &slackWorkspaceSession{
		plugin:      p,
		id:          req.SessionID,
		renderer:    req.Renderer,
		hasWidgets:  slices.Contains(req.EffectiveRenderCapabilities(), godeplugin.CapabilityWidgets),
		version:     1,
		tab:         "channels",
		channelMeta: map[string]Channel{},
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
	s.plugin.workspaceMu.Lock()
	delete(s.plugin.workspaceSessions, s.id)
	s.plugin.workspaceMu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) loadInitial(ctx context.Context, targetCh, targetTS string) {
	b := s.plugin.getBackend()
	if b == nil || !b.Configured() {
		return
	}
	_ = s.reloadChannels(ctx, false)

	chID := strings.TrimSpace(targetCh)
	if chID == "" {
		s.mu.Lock()
		if len(s.channels) > 0 {
			chID = s.channels[0].ID
		}
		s.mu.Unlock()
	}
	if chID != "" {
		_ = s.selectChannel(ctx, chID, false)
		if targetTS != "" {
			_ = s.openThread(ctx, chID, targetTS, false)
		}
	}
}

func (s *slackWorkspaceSession) channelTypesForTab(tab string) string {
	if tab == "dms" {
		return "im,mpim"
	}
	return "public_channel,private_channel"
}

func (s *slackWorkspaceSession) reloadChannels(ctx context.Context, refresh bool) error {
	s.mu.Lock()
	tab := s.tab
	s.mu.Unlock()
	if tab == "search" {
		tab = "channels"
	}
	page, err := s.plugin.cachedListChannels(ctx, s.channelTypesForTab(tab), "", 30, refresh)
	if err != nil {
		s.setError("加载频道失败: " + err.Error())
		return err
	}
	s.mu.Lock()
	s.channels = page.Channels
	for _, ch := range page.Channels {
		s.channelMeta[ch.ID] = ch
	}
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) selectChannel(ctx context.Context, channelID string, refresh bool) error {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil
	}
	page, err := s.plugin.cachedReadChannel(ctx, channelID, "", 20, refresh)
	if err != nil {
		s.setError("读取频道消息失败: " + err.Error())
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
	s.messages = page.Messages
	s.hasMoreMsgs = page.HasMore
	s.nextMsgCursor = page.NextCursor
	if !slices.Contains(s.openTabIDs, channelID) {
		s.openTabIDs = append(s.openTabIDs, channelID)
		if len(s.openTabIDs) > 10 {
			s.openTabIDs = s.openTabIDs[len(s.openTabIDs)-10:]
		}
	}
	s.threadTS = ""
	s.threadMessages = nil
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) loadMoreMessages(ctx context.Context) {
	s.mu.Lock()
	chID := s.activeID
	cursor := s.nextMsgCursor
	s.mu.Unlock()
	if chID == "" || cursor == "" {
		return
	}
	page, err := s.plugin.cachedReadChannel(ctx, chID, cursor, 20, true)
	if err != nil {
		s.setError("加载更多消息失败: " + err.Error())
		return
	}
	s.mu.Lock()
	s.messages = append(s.messages, page.Messages...)
	s.hasMoreMsgs = page.HasMore
	s.nextMsgCursor = page.NextCursor
	s.errMsg = ""
	s.mu.Unlock()
}

func (s *slackWorkspaceSession) openThread(ctx context.Context, channelID, threadTS string, refresh bool) error {
	channelID = strings.TrimSpace(channelID)
	threadTS = strings.TrimSpace(threadTS)
	if channelID == "" || threadTS == "" {
		return nil
	}
	page, err := s.plugin.cachedReadThread(ctx, channelID, threadTS, "", 30, refresh)
	if err != nil {
		s.setError("读取 Thread 失败: " + err.Error())
		return err
	}
	s.mu.Lock()
	s.threadTS = threadTS
	s.threadMessages = page.Messages
	s.errMsg = ""
	s.mu.Unlock()
	return nil
}

func (s *slackWorkspaceSession) runSearch(ctx context.Context, query string, refresh bool) {
	query = strings.TrimSpace(query)
	s.mu.Lock()
	s.tab = "search"
	s.query = query
	s.mu.Unlock()
	if query == "" {
		s.mu.Lock()
		s.searchHits = nil
		s.mu.Unlock()
		return
	}
	page, err := s.plugin.cachedSearch(ctx, query, 15, refresh)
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
	mode := ""
	label := "未配置"
	var latencyMs int64
	if b != nil {
		mode = b.Mode()
		label = b.StatusLabel()
		latencyMs = b.Stats().LastLatency.Milliseconds()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	channels := make([]Channel, len(s.channels))
	for i, ch := range s.channels {
		ch.Pinned = s.plugin.isPinned(ch)
		channels[i] = ch
	}
	tabs := make([]Channel, 0, len(s.openTabIDs))
	for _, id := range s.openTabIDs {
		if ch, ok := s.channelMeta[id]; ok {
			tabs = append(tabs, ch)
		} else {
			tabs = append(tabs, Channel{ID: id, Name: id, Kind: "public"})
		}
	}
	var active *Channel
	if s.activeID != "" {
		if ch, ok := s.channelMeta[s.activeID]; ok {
			cp := ch
			cp.Pinned = s.plugin.isPinned(cp)
			active = &cp
		} else {
			active = &Channel{ID: s.activeID, Name: s.activeID, Kind: "public"}
		}
	}

	return slackPanelViewModel{
		Configured:     configured,
		BackendMode:    mode,
		BackendLabel:   label,
		Tab:            s.tab,
		Query:          s.query,
		Channels:       channels,
		OpenTabs:       tabs,
		ActiveChannel:  active,
		Messages:       slices.Clone(s.messages),
		HasMoreMsgs:    s.hasMoreMsgs,
		NextMsgCursor:  s.nextMsgCursor,
		ThreadTS:       s.threadTS,
		ThreadMessages: slices.Clone(s.threadMessages),
		SearchHits:     slices.Clone(s.searchHits),
		Notice:         s.notice,
		NoticeTone:     s.noticeTone,
		Error:          s.errMsg,
		LastLatencyMs:  latencyMs,
	}
}

func (s *slackWorkspaceSession) View(ctx context.Context, _ godeplugin.ViewRequest) (godeplugin.ViewResult, error) {
	if ctx.Err() != nil {
		return godeplugin.ViewResult{}, ctx.Err()
	}
	vm := s.snapshotViewModel()
	s.mu.Lock()
	ver := s.version
	draft := s.draftText
	replyDraft := s.replyDraft
	s.mu.Unlock()

	if s.renderer == "webview" {
		raw, err := json.Marshal(vm)
		if err != nil {
			return godeplugin.ViewResult{}, err
		}
		return godeplugin.ViewResult{
			ViewVersion: ver,
			Root: &godeplugin.Node{
				ID:     "page",
				Type:   "webview",
				Props:  godeplugin.NodeProps{Data: raw},
				Events: []string{"message"},
			},
		}, nil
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

// nativeWidgetsView builds a rich native panel using Gode's M0-M4 ui.widgets/1 controls
// (split, searchable list, card, markdown, badge, divider).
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

	// Left pane: tabs + searchable list of channels / DMs / search hits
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
		listItems := make([]godeplugin.ListItem, 0, len(vm.Channels))
		selectedID := ""
		for _, ch := range vm.Channels {
			itemID := "ch_" + sanitizeSurfaceToken(ch.ID)
			badge := ""
			tone := ""
			if ch.Pinned {
				badge = "常用"
				tone = "accent"
			} else if ch.Kind == "private" {
				badge = "私密"
				tone = "muted"
			}
			listItems = append(listItems, godeplugin.ListItem{
				ID:       itemID,
				Title:    formatChannelDisplay(ch),
				Subtitle: truncateRunes(firstNonEmpty(ch.Topic, ch.Purpose, ch.ID), 56),
				Badge:    badge,
				Tone:     tone,
			})
			if vm.ActiveChannel != nil && ch.ID == vm.ActiveChannel.ID {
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

	// Right pane: header + status/error + markdown message stream + thread card + composer
	rightChildren := []godeplugin.Node{}
	headerTitle := "选择一个 Slack 频道"
	headerSub := vm.BackendLabel
	if vm.ActiveChannel != nil {
		headerTitle = formatChannelDisplay(*vm.ActiveChannel)
		if vm.ActiveChannel.Topic != "" {
			headerSub = truncateRunes(vm.ActiveChannel.Topic, 120)
		}
	}
	rightChildren = append(rightChildren, godeplugin.Node{
		ID:    "right_toolbar",
		Type:  "row",
		Props: godeplugin.NodeProps{Gap: 8},
		Children: []godeplugin.Node{
			{ID: "ch_title", Type: "text", Props: godeplugin.NodeProps{Text: headerTitle, Tone: "accent", Grow: 1}},
			{ID: "mode_badge", Type: "badge", Props: godeplugin.NodeProps{Text: truncateRunes(vm.BackendLabel, 32), Tone: "success"}},
			{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "刷新"}, Events: []string{"activate"}},
		},
	})
	if headerSub != "" {
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "ch_sub",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: headerSub, Tone: "muted"},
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

	if len(vm.Messages) == 0 {
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "empty_msgs",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: "暂无消息，或从左侧选择一个频道。", Tone: "muted"},
		})
	} else {
		var md strings.Builder
		for i, m := range vm.Messages {
			if i >= 20 {
				break
			}
			md.WriteString(fmt.Sprintf("**%s** `%s`\n\n%s\n\n---\n\n", m.Author, m.TimeText, m.Text))
		}
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "feed_card",
			Type:  "card",
			Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: fmt.Sprintf("最近消息（%d 条）", len(vm.Messages))}},
			Children: []godeplugin.Node{
				{ID: "feed_md", Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: md.String()}}},
			},
		})
		// Expose quick buttons to open Threads for messages with replies.
		threadBtns := []godeplugin.Node{}
		for i, m := range vm.Messages {
			if i >= 8 || m.TS == "" {
				continue
			}
			if m.ReplyCount > 0 {
				threadBtns = append(threadBtns, godeplugin.Node{
					ID:     fmt.Sprintf("thread_%d", i),
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: fmt.Sprintf("查看 %s 的 Thread (%d)", truncateRunes(m.Author, 12), m.ReplyCount)},
					Events: []string{"activate"},
				})
			}
		}
		if len(threadBtns) > 0 {
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:       "thread_btn_row",
				Type:     "row",
				Props:    godeplugin.NodeProps{Gap: 6},
				Children: threadBtns,
			})
		}
	}

	if vm.ThreadTS != "" && len(vm.ThreadMessages) > 0 {
		var tmd strings.Builder
		for _, tm := range vm.ThreadMessages {
			tmd.WriteString(fmt.Sprintf("**%s** `%s`\n\n%s\n\n", tm.Author, tm.TimeText, tm.Text))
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
						{ID: "thread_close", Type: "button", Props: godeplugin.NodeProps{Text: "关闭"}, Events: []string{"activate"}},
					},
				},
			},
		})
	}

	if vm.ActiveChannel != nil {
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:    "composer_row",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "composer_input", Type: "input", Props: godeplugin.NodeProps{Value: draft, Placeholder: "发送消息到 " + formatChannelDisplay(*vm.ActiveChannel) + "…", Grow: 1}, Events: []string{"change"}},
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
	if s.renderer == "webview" {
		if req.Type != "message" {
			return godeplugin.EventResult{}, &godeplugin.RPCError{Code: godeplugin.CodeValidation, Message: "不支持的页面事件"}
		}
		var msg slackWebMessage
		if err := json.Unmarshal(req.Payload, &msg); err != nil {
			return godeplugin.EventResult{}, &godeplugin.RPCError{Code: godeplugin.CodeValidation, Message: "无效的页面消息"}
		}
		s.handleWebMessage(ctx, msg)
	} else {
		s.handleNativeEvent(ctx, req)
	}

	s.mu.Lock()
	s.version++
	ver := s.version
	s.mu.Unlock()
	return godeplugin.EventResult{
		State:       godeplugin.State{StateID: "panel"},
		OpID:        req.OpID,
		Refresh:     "view",
		ViewVersion: ver,
	}, nil
}

func (s *slackWorkspaceSession) handleWebMessage(ctx context.Context, msg slackWebMessage) {
	switch msg.Op {
	case "switchTab":
		tab := strings.TrimSpace(msg.Tab)
		if tab != "channels" && tab != "dms" && tab != "search" {
			tab = "channels"
		}
		s.mu.Lock()
		s.tab = tab
		s.mu.Unlock()
		if tab != "search" {
			_ = s.reloadChannels(ctx, false)
		}

	case "selectChannel":
		_ = s.selectChannel(ctx, msg.ChannelID, false)

	case "closeTab":
		id := strings.TrimSpace(msg.ChannelID)
		s.mu.Lock()
		next := make([]string, 0, len(s.openTabIDs))
		for _, t := range s.openTabIDs {
			if t != id {
				next = append(next, t)
			}
		}
		s.openTabIDs = next
		wasActive := s.activeID == id
		var fallback string
		if wasActive && len(next) > 0 {
			fallback = next[len(next)-1]
		} else if wasActive {
			s.activeID = ""
			s.messages = nil
			s.threadTS = ""
			s.threadMessages = nil
		}
		s.mu.Unlock()
		if wasActive && fallback != "" {
			_ = s.selectChannel(ctx, fallback, false)
		}

	case "refreshAll":
		s.plugin.cache.Clear()
		_ = s.reloadChannels(ctx, true)
		s.mu.Lock()
		activeID := s.activeID
		threadTS := s.threadTS
		s.mu.Unlock()
		if activeID != "" {
			_ = s.selectChannel(ctx, activeID, true)
			if threadTS != "" {
				_ = s.openThread(ctx, activeID, threadTS, true)
			}
		}
		s.setNotice("已刷新最新 Slack 数据", "ok")

	case "refreshChannel":
		chID := strings.TrimSpace(msg.ChannelID)
		if chID == "" {
			s.mu.Lock()
			chID = s.activeID
			s.mu.Unlock()
		}
		if chID != "" {
			_ = s.selectChannel(ctx, chID, true)
			s.setNotice("已刷新频道消息", "ok")
		}

	case "loadMore":
		s.loadMoreMessages(ctx)

	case "openThread":
		chID := strings.TrimSpace(msg.ChannelID)
		if chID == "" {
			s.mu.Lock()
			chID = s.activeID
			s.mu.Unlock()
		}
		if chID != "" && msg.ThreadTS != "" {
			_ = s.openThread(ctx, chID, msg.ThreadTS, false)
		}

	case "closeThread":
		s.mu.Lock()
		s.threadTS = ""
		s.threadMessages = nil
		s.mu.Unlock()

	case "search":
		s.runSearch(ctx, msg.Query, true)

	case "openHit":
		if msg.ChannelID != "" {
			_ = s.selectChannel(ctx, msg.ChannelID, false)
			if msg.ThreadTS != "" {
				_ = s.openThread(ctx, msg.ChannelID, msg.ThreadTS, false)
			}
		}

	case "sendMessage":
		chID := strings.TrimSpace(msg.ChannelID)
		if chID == "" {
			s.mu.Lock()
			chID = s.activeID
			s.mu.Unlock()
		}
		text := strings.TrimSpace(msg.Text)
		if chID == "" || text == "" {
			s.setError("频道和消息内容不能为空")
			return
		}
		b := s.plugin.getBackend()
		if b == nil || !b.Configured() {
			s.setError("Slack 尚未配置")
			return
		}
		sent, err := b.SendMessage(ctx, chID, msg.ThreadTS, text)
		if err != nil {
			s.setError("发送失败: " + err.Error())
			return
		}
		s.plugin.cache.InvalidateChannel(chID)
		if msg.ThreadTS != "" {
			s.plugin.cache.InvalidateThread(chID, msg.ThreadTS)
			s.mu.Lock()
			s.threadMessages = append(s.threadMessages, sent)
			s.mu.Unlock()
			s.setNotice("已回复 Thread", "ok")
		} else {
			s.mu.Lock()
			s.messages = append([]Message{sent}, s.messages...)
			s.mu.Unlock()
			s.setNotice("消息已发送", "ok")
		}

	case "addReaction":
		chID := strings.TrimSpace(msg.ChannelID)
		if chID == "" {
			s.mu.Lock()
			chID = s.activeID
			s.mu.Unlock()
		}
		b := s.plugin.getBackend()
		if b == nil || !b.Configured() {
			s.setError("Slack 尚未配置")
			return
		}
		emoji := strings.Trim(strings.TrimSpace(msg.Emoji), ":")
		if emoji == "" {
			emoji = "thumbsup"
		}
		if err := b.AddReaction(ctx, chID, msg.Timestamp, emoji); err != nil {
			s.setError("添加表情失败: " + err.Error())
			return
		}
		s.mu.Lock()
		for i := range s.messages {
			if s.messages[i].TS == msg.Timestamp {
				found := false
				for j := range s.messages[i].Reactions {
					if s.messages[i].Reactions[j].Name == emoji {
						s.messages[i].Reactions[j].Count++
						s.messages[i].Reactions[j].Mine = true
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
		s.mu.Unlock()
		s.setNotice("已添加表情 :"+emoji+":", "ok")

	case "togglePin":
		if msg.ChannelID != "" {
			pinned := s.plugin.togglePin(msg.ChannelID)
			if pinned {
				s.setNotice("已置顶到常用频道", "ok")
			} else {
				s.setNotice("已取消置顶", "info")
			}
			_ = s.reloadChannels(ctx, false)
		}

	case "prepareAI":
		s.setNotice("已复制该讨论上下文，可直接粘贴到 Gode AI 对话框（或在左侧栏右键点击「发给 AI 分析」一键注入）", "ok")
	}
}

func (s *slackWorkspaceSession) handleNativeEvent(ctx context.Context, req godeplugin.EventRequest) {
	switch req.NodeID {
	case "refresh":
		s.handleWebMessage(ctx, slackWebMessage{Op: "refreshAll"})
	case "sb_tabs":
		var payload struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		s.handleWebMessage(ctx, slackWebMessage{Op: "switchTab", Tab: payload.Value})
	case "channel_list":
		var payload struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		if chID := s.resolveChannelIDByListItem(payload.ID); chID != "" {
			_ = s.selectChannel(ctx, chID, false)
		}
	case "hit_list":
		var payload struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Payload, &payload)
		if chID, ts := s.resolveHitByListItem(payload.ID); chID != "" {
			s.handleWebMessage(ctx, slackWebMessage{Op: "openHit", ChannelID: chID, ThreadTS: ts})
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
		s.runSearch(ctx, q, true)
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
		text := s.draftText
		s.draftText = ""
		s.mu.Unlock()
		s.handleWebMessage(ctx, slackWebMessage{Op: "sendMessage", Text: text})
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
		text := s.replyDraft
		ts := s.threadTS
		s.replyDraft = ""
		s.mu.Unlock()
		s.handleWebMessage(ctx, slackWebMessage{Op: "sendMessage", ThreadTS: ts, Text: text})
	case "thread_close":
		s.handleWebMessage(ctx, slackWebMessage{Op: "closeThread"})
	default:
		if strings.HasPrefix(req.NodeID, "thread_") {
			var idx int
			if _, err := fmt.Sscanf(req.NodeID, "thread_%d", &idx); err == nil {
				s.mu.Lock()
				var chID, ts string
				if idx >= 0 && idx < len(s.messages) {
					chID = s.activeID
					ts = s.messages[idx].TS
				}
				s.mu.Unlock()
				if chID != "" && ts != "" {
					_ = s.openThread(ctx, chID, ts, false)
				}
			}
		} else if strings.HasPrefix(req.NodeID, "pick_") {
			parts := strings.SplitN(req.NodeID, "_", 3)
			if len(parts) == 3 {
				if chID := s.resolveChannelIDByListItem("ch_" + parts[2]); chID != "" {
					_ = s.selectChannel(ctx, chID, false)
				}
			}
		}
	}
}

func (s *slackWorkspaceSession) resolveChannelIDByListItem(itemID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.channels {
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
