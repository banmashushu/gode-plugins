package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const pluginVersion = "0.1.7"

// SlackPlugin implements godeplugin.Handler, godeplugin.EventHandler, and
// godeplugin.Provider for Slack.
type SlackPlugin struct {
	godeplugin.BaseHandler

	mu            sync.RWMutex
	server        *godeplugin.Server
	hasEvents     bool
	backend       Backend
	backendMode   string
	claudeBin     string
	claudeModel   string
	slackToken    string
	slackBase     string
	pinned        map[string]bool
	manualOrder   []string        // user-specified manual order of channel IDs
	recentOrder   []string        // most recently opened/interacted channel IDs
	hidden        map[string]bool // hidden/muted channel IDs
	hiddenMsgs    map[string]bool // hidden message keys ("channelID:ts")
	hideJoinNoise bool
	cache         *slackCache
	account       AccountInfo
	locale        string

	workspaceMu       sync.Mutex
	workspaceTarget   string
	workspaceThreadTS string
	workspaceSessions map[string]*slackWorkspaceSession

	sfMu    sync.Mutex
	sfCalls map[string]*sfCall
}

type sfCall struct {
	done chan struct{}
	val  any
	err  error
}

func (p *SlackPlugin) doSingleflight(ctx context.Context, key string, fn func(context.Context) (any, error)) (any, error) {
	p.sfMu.Lock()
	if p.sfCalls == nil {
		p.sfCalls = map[string]*sfCall{}
	}
	if existing, ok := p.sfCalls[key]; ok {
		p.sfMu.Unlock()
		select {
		case <-existing.done:
			return existing.val, existing.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &sfCall{done: make(chan struct{})}
	p.sfCalls[key] = c
	p.sfMu.Unlock()

	val, err := fn(ctx)
	c.val, c.err = val, err
	close(c.done)

	p.sfMu.Lock()
	if p.sfCalls[key] == c {
		delete(p.sfCalls, key)
	}
	p.sfMu.Unlock()
	return val, err
}

func NewSlackPlugin() *SlackPlugin {
	return &SlackPlugin{
		backendMode:   BackendModeClaudeRelay,
		claudeModel:   "haiku",
		pinned:        map[string]bool{},
		hidden:        map[string]bool{},
		hiddenMsgs:    map[string]bool{},
		hideJoinNoise: true,
		cache:         newSlackCache(120 * time.Second),
		locale:        "zh-Hans",
	}
}

func (p *SlackPlugin) SetServer(s *godeplugin.Server) {
	p.mu.Lock()
	p.server = s
	p.mu.Unlock()
}

// SubscriptionsChanged implements godeplugin.EventHandler.
func (p *SlackPlugin) SubscriptionsChanged(context.Context, godeplugin.Subscriptions) {}

// WorkspaceEvent implements godeplugin.EventHandler.
func (p *SlackPlugin) WorkspaceEvent(context.Context, godeplugin.WorkspaceEvent) {}

// SetBackend injects a custom Backend (primarily for unit tests).
func (p *SlackPlugin) SetBackend(b Backend) {
	p.mu.Lock()
	old := p.backend
	p.backend = b
	if b != nil {
		p.backendMode = b.Mode()
	}
	p.mu.Unlock()
	if old != nil && old != b {
		_ = old.Close()
	}
	p.cache.Clear()
}

func (p *SlackPlugin) getBackend() Backend {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.backend
}

func (p *SlackPlugin) eventsEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hasEvents && p.server != nil
}

func (p *SlackPlugin) notifyHost(level, message string) {
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	if srv != nil {
		_ = srv.Notify(level, message)
	}
}

func (p *SlackPlugin) persistHostState(st godeplugin.HostPersistStateParams) {
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	if srv != nil {
		_ = srv.PersistState(st)
	}
}

func resolveSecretValue(val string) string {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(val, "$") && len(val) > 1 {
		return strings.TrimSpace(os.Getenv(val[1:]))
	}
	return val
}

func parseCSVSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		p := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "#"))
		if p != "" {
			out[p] = true
		}
	}
	return out
}

func parseCSVList(raw string) []string {
	seen := map[string]bool{}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		key := strings.ToLower(p)
		if p != "" && !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return out
}

func formatSetCSV(m map[string]bool) string {
	list := make([]string, 0, len(m))
	for k, ok := range m {
		if ok && k != "" {
			list = append(list, k)
		}
	}
	sort.Strings(list)
	return strings.Join(list, ", ")
}

func (p *SlackPlugin) isPinned(ch Channel) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.pinned[strings.ToLower(ch.ID)] {
		return true
	}
	return p.pinned[strings.ToLower(ch.Name)]
}

func (p *SlackPlugin) isHidden(ch Channel) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hidden[strings.ToLower(ch.ID)]
}

func (p *SlackPlugin) hiddenCount() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.hidden)
}

func (p *SlackPlugin) isMessageHidden(channelID, ts string) bool {
	if ts == "" {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hiddenMsgs[strings.ToLower(channelID)+":"+ts]
}

func (p *SlackPlugin) hideMessage(channelID, ts string) {
	if channelID == "" || ts == "" {
		return
	}
	p.mu.Lock()
	if p.hiddenMsgs == nil {
		p.hiddenMsgs = map[string]bool{}
	}
	p.hiddenMsgs[strings.ToLower(channelID)+":"+ts] = true
	p.mu.Unlock()
}

func (p *SlackPlugin) shouldHideJoinNoise() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hideJoinNoise
}

func (p *SlackPlugin) toggleHideJoinNoise() bool {
	p.mu.Lock()
	p.hideJoinNoise = !p.hideJoinNoise
	val := p.hideJoinNoise
	p.mu.Unlock()
	p.persistHostState(godeplugin.HostPersistStateParams{
		Config: map[string]string{"hideJoinNoise": strconv.FormatBool(val)},
	})
	return val
}

func isJoinNoiseMessage(text string) bool {
	s := strings.TrimSpace(text)
	return strings.HasSuffix(s, "has joined the channel") ||
		strings.HasSuffix(s, "has left the channel") ||
		strings.HasSuffix(s, "has joined the group")
}

func (p *SlackPlugin) filterVisibleMessages(channelID string, msgs []Message) []Message {
	hideNoise := p.shouldHideJoinNoise()
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if p.isMessageHidden(channelID, m.TS) {
			continue
		}
		if hideNoise && isJoinNoiseMessage(m.Text) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (p *SlackPlugin) markRecent(channelID string) {
	id := strings.TrimSpace(channelID)
	if id == "" {
		return
	}
	p.mu.Lock()
	next := make([]string, 0, len(p.recentOrder)+1)
	next = append(next, id)
	for _, existing := range p.recentOrder {
		if !strings.EqualFold(existing, id) {
			next = append(next, existing)
			if len(next) >= 40 {
				break
			}
		}
	}
	p.recentOrder = next
	p.mu.Unlock()
}

func (p *SlackPlugin) togglePin(channelID string) bool {
	return p.togglePinWithRefresh(channelID, true)
}

func (p *SlackPlugin) togglePinWithRefresh(channelID string, refreshViews bool) bool {
	norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(channelID), "#"))
	if norm == "" {
		return false
	}
	p.mu.Lock()
	if p.pinned == nil {
		p.pinned = map[string]bool{}
	}
	nowPinned := !p.pinned[norm]
	if nowPinned {
		p.pinned[norm] = true
	} else {
		delete(p.pinned, norm)
	}
	serialized := formatSetCSV(p.pinned)
	p.mu.Unlock()

	p.persistHostState(godeplugin.HostPersistStateParams{
		Config:       map[string]string{"pinnedChannels": serialized},
		RefreshLocal: refreshViews,
		RefreshViews: refreshViews,
	})
	return nowPinned
}

func (p *SlackPlugin) setChannelHidden(channelID string, hide bool) bool {
	return p.setChannelHiddenWithRefresh(channelID, hide, true)
}

func (p *SlackPlugin) setChannelHiddenWithRefresh(channelID string, hide bool, refreshViews bool) bool {
	norm := strings.ToLower(strings.TrimSpace(channelID))
	if norm == "" {
		return false
	}
	p.mu.Lock()
	if p.hidden == nil {
		p.hidden = map[string]bool{}
	}
	if hide {
		p.hidden[norm] = true
	} else {
		delete(p.hidden, norm)
	}
	serialized := formatSetCSV(p.hidden)
	p.mu.Unlock()

	p.persistHostState(godeplugin.HostPersistStateParams{
		Config:       map[string]string{"hiddenChannels": serialized},
		RefreshLocal: refreshViews,
		RefreshViews: refreshViews,
	})
	return hide
}

// moveChannelOrder shifts channelID up (delta < 0) or down (delta > 0) within the
// current visible channel list and persists the manual order.
func (p *SlackPlugin) moveChannelOrder(channelID string, visible []Channel, delta int) bool {
	return p.moveChannelOrderWithRefresh(channelID, visible, delta, true)
}

func (p *SlackPlugin) moveChannelOrderWithRefresh(channelID string, visible []Channel, delta int, refreshViews bool) bool {
	target := strings.TrimSpace(channelID)
	if target == "" || delta == 0 || len(visible) < 2 {
		return false
	}
	ids := make([]string, 0, len(visible))
	idx := -1
	for i, ch := range visible {
		ids = append(ids, ch.ID)
		if strings.EqualFold(ch.ID, target) {
			idx = i
		}
	}
	if idx < 0 {
		return false
	}
	nextIdx := idx + delta
	if nextIdx < 0 || nextIdx >= len(ids) {
		return false
	}
	ids[idx], ids[nextIdx] = ids[nextIdx], ids[idx]

	// Merge updated relative order into p.manualOrder while preserving other tabs' IDs.
	inVisible := map[string]bool{}
	for _, id := range ids {
		inVisible[strings.ToLower(id)] = true
	}
	p.mu.Lock()
	merged := make([]string, 0, len(p.manualOrder)+len(ids))
	merged = append(merged, ids...)
	for _, oldID := range p.manualOrder {
		if !inVisible[strings.ToLower(oldID)] {
			merged = append(merged, oldID)
		}
	}
	p.manualOrder = merged
	serialized := strings.Join(merged, ", ")
	p.mu.Unlock()

	p.persistHostState(godeplugin.HostPersistStateParams{
		Config:       map[string]string{"channelOrder": serialized},
		RefreshLocal: refreshViews,
		RefreshViews: refreshViews,
	})
	return true
}

func (p *SlackPlugin) applyConfig(cfg, sec map[string]string) {
	mode := strings.TrimSpace(cfg["backendMode"])
	if mode == "" {
		mode = BackendModeClaudeRelay
	}
	claudeBin := strings.TrimSpace(cfg["claudeBin"])
	claudeModel := strings.TrimSpace(cfg["claudeModel"])
	if claudeModel == "" {
		claudeModel = "haiku"
	}
	slackToken := resolveSecretValue(sec["slackToken"])
	if slackToken == "" {
		slackToken = resolveSecretValue(cfg["slackToken"])
	}
	slackBase := strings.TrimSpace(cfg["slackApiBase"])
	ttlSec := 120
	if raw := strings.TrimSpace(cfg["cacheTTLSeconds"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 10 && n <= 3600 {
			ttlSec = n
		}
	}
	hideNoise := true
	if raw := strings.TrimSpace(cfg["hideJoinNoise"]); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			hideNoise = b
		}
	}

	p.mu.Lock()
	changed := mode != p.backendMode ||
		claudeBin != p.claudeBin ||
		claudeModel != p.claudeModel ||
		slackToken != p.slackToken ||
		slackBase != p.slackBase ||
		p.backend == nil

	p.backendMode = mode
	p.claudeBin = claudeBin
	p.claudeModel = claudeModel
	p.slackToken = slackToken
	p.slackBase = slackBase
	p.pinned = parseCSVSet(cfg["pinnedChannels"])
	p.manualOrder = parseCSVList(cfg["channelOrder"])
	p.hidden = parseCSVSet(cfg["hiddenChannels"])
	p.hideJoinNoise = hideNoise
	p.cache.SetTTL(time.Duration(ttlSec) * time.Second)

	var old Backend
	if changed {
		old = p.backend
		switch mode {
		case BackendModeToken:
			p.backend = NewSlackTokenBackend(slackToken, slackBase)
		default:
			p.backend = NewClaudeRelayBackend(claudeBin, claudeModel)
		}
		p.account = AccountInfo{}
	}
	p.mu.Unlock()

	if old != nil {
		_ = old.Close()
		p.cache.Clear()
	}
}

func (p *SlackPlugin) Initialize(_ context.Context, params godeplugin.InitParams) (godeplugin.InitResult, error) {
	if params.Locale != "" {
		p.mu.Lock()
		p.locale = params.Locale
		p.mu.Unlock()
	}
	p.applyConfig(params.Config, params.Secrets)

	negotiated := godeplugin.NegotiateCapabilities(params.HostCapabilities, []string{godeplugin.CapabilityEvents})
	p.mu.Lock()
	p.hasEvents = slices.Contains(negotiated, godeplugin.CapabilityEvents)
	p.mu.Unlock()

	b := p.getBackend()
	connected := b != nil && b.Configured()
	status := "未配置"
	if connected {
		status = b.StatusLabel()
	}
	caps := []string{
		"sidebar",
		"documents",
		"actions",
		"mcp",
		"ai",
		godeplugin.CapabilityProviders,
	}
	caps = append(caps, negotiated...)

	return godeplugin.InitResult{
		Name:            "Slack",
		Version:         pluginVersion,
		ProtocolVersion: godeplugin.ProtocolVersion,
		Capabilities:    caps,
		StatusText:      status,
		Connected:       connected,
	}, nil
}

func (p *SlackPlugin) ConfigChanged(_ context.Context, params godeplugin.ConfigChangedParams) error {
	p.applyConfig(params.Config, params.Secrets)
	b := p.getBackend()
	connected := b != nil && b.Configured()
	status := "未配置"
	if connected {
		status = b.StatusLabel()
	}
	p.persistHostState(godeplugin.HostPersistStateParams{
		StatusText:   status,
		Connected:    &connected,
		RefreshViews: true,
	})
	p.invalidateWorkspaceSessions()
	return nil
}

func (p *SlackPlugin) Shutdown(context.Context) error {
	p.mu.Lock()
	b := p.backend
	p.backend = nil
	p.mu.Unlock()
	if b != nil {
		return b.Close()
	}
	return nil
}

func (p *SlackPlugin) TestConnection(ctx context.Context) (godeplugin.TestConnectionResult, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return godeplugin.TestConnectionResult{
			OK:      false,
			Message: "Slack 插件尚未配置：请确认本机已安装 Claude Code（且已连接 claude.ai Slack），或切换为 Slack Token 模式",
		}, nil
	}
	testCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	info, err := b.TestConnection(testCtx)
	if err != nil {
		return godeplugin.TestConnectionResult{
			OK:      false,
			Message: err.Error(),
		}, nil
	}
	p.mu.Lock()
	p.account = info
	p.mu.Unlock()
	return godeplugin.TestConnectionResult{
		OK:      true,
		Message: info.Detail,
		Account: strings.TrimSpace(fmt.Sprintf("%s · %s", info.Workspace, info.User)),
	}, nil
}

// cachedRawListChannels fetches raw channels (including hidden ones so callers can
// apply any filter mode), using cache + in-flight singleflight deduplication.
func (p *SlackPlugin) cachedRawListChannels(ctx context.Context, types, cursor string, limit int, refresh bool) (ChannelPage, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return ChannelPage{}, fmt.Errorf("Slack 未配置")
	}
	cacheKey := types
	if cursor == "" && !refresh {
		if page, ok := p.cache.GetChannels(cacheKey); ok {
			return page, nil
		}
		v, err := p.doSingleflight(ctx, "ch:"+cacheKey, func(sfCtx context.Context) (any, error) {
			if page, ok := p.cache.GetChannels(cacheKey); ok {
				return page, nil
			}
			page, err := b.ListChannels(sfCtx, types, "", limit)
			if err != nil {
				return ChannelPage{}, err
			}
			p.cache.PutChannels(cacheKey, page)
			return page, nil
		})
		if err != nil {
			return ChannelPage{}, err
		}
		return v.(ChannelPage), nil
	}
	page, err := b.ListChannels(ctx, types, cursor, limit)
	if err != nil {
		return ChannelPage{}, err
	}
	if cursor == "" {
		p.cache.PutChannels(cacheKey, page)
	}
	return page, nil
}

// cachedListChannels returns channels sorted and filtered according to default ordering.
func (p *SlackPlugin) cachedListChannels(ctx context.Context, types, cursor string, limit int, refresh bool) (ChannelPage, error) {
	page, err := p.cachedRawListChannels(ctx, types, cursor, limit, refresh)
	if err != nil {
		return ChannelPage{}, err
	}
	return p.organizeChannels(page, "default", false), nil
}

// organizeChannels applies hidden filtering and smart/manual ordering:
//   - filterMode: "default", "pinned", "im_only", "mpim_only", "alpha", "hidden"
func (p *SlackPlugin) organizeChannels(page ChannelPage, filterMode string, includeHidden bool) ChannelPage {
	p.mu.RLock()
	manualRank := make(map[string]int, len(p.manualOrder))
	for i, id := range p.manualOrder {
		manualRank[strings.ToLower(id)] = i
	}
	recentRank := make(map[string]int, len(p.recentOrder))
	for i, id := range p.recentOrder {
		recentRank[strings.ToLower(id)] = i
	}
	p.mu.RUnlock()

	filtered := make([]Channel, 0, len(page.Channels))
	for _, ch := range page.Channels {
		ch.Pinned = p.isPinned(ch)
		hidden := p.isHidden(ch)
		switch filterMode {
		case "hidden":
			if !hidden {
				continue
			}
		default:
			if hidden && !includeHidden {
				continue
			}
		}
		switch filterMode {
		case "pinned":
			if !ch.Pinned {
				continue
			}
		case "im_only":
			if ch.Kind != "im" {
				continue
			}
		case "mpim_only":
			if ch.Kind != "mpim" {
				continue
			}
		}
		filtered = append(filtered, ch)
	}

	if filterMode == "alpha" {
		sort.SliceStable(filtered, func(i, j int) bool {
			return strings.ToLower(filtered[i].Name) < strings.ToLower(filtered[j].Name)
		})
		page.Channels = filtered
		return page
	}

	// Default / smart ordering:
	// 1. Pinned channels first
	// 2. User manual order (channelOrder)
	// 3. Recently opened/chatted channels (recentOrder)
	// 4. For DMs: 1-on-1 DMs ("im") before Group DMs ("mpim")
	// 5. Alphabetical name as tie-breaker for DMs (keeps original order for channels)
	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		ma, hasMA := manualRank[strings.ToLower(a.ID)]
		mb, hasMB := manualRank[strings.ToLower(b.ID)]
		if hasMA != hasMB {
			return hasMA
		}
		if hasMA && hasMB && ma != mb {
			return ma < mb
		}
		ra, hasRA := recentRank[strings.ToLower(a.ID)]
		rb, hasRB := recentRank[strings.ToLower(b.ID)]
		if hasRA != hasRB {
			return hasRA
		}
		if hasRA && hasRB && ra != rb {
			return ra < rb
		}
		if cmp := compareSlackTS(a.LastTS, b.LastTS); cmp != 0 {
			return cmp > 0
		}
		if (a.Kind == "im" || a.Kind == "mpim") && (b.Kind == "im" || b.Kind == "mpim") && a.Kind != b.Kind {
			return a.Kind == "im"
		}
		return false
	})

	page.Channels = filtered
	return page
}

func (p *SlackPlugin) cachedReadChannel(ctx context.Context, channelID, cursor string, limit int, refresh bool) (MessagePage, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return MessagePage{}, fmt.Errorf("Slack 未配置")
	}
	if cursor == "" && !refresh {
		if page, ok := p.cache.GetMessages(channelID); ok {
			return page, nil
		}
		v, err := p.doSingleflight(ctx, "msg:"+strings.ToLower(channelID), func(sfCtx context.Context) (any, error) {
			if page, ok := p.cache.GetMessages(channelID); ok {
				return page, nil
			}
			page, err := b.ReadChannel(sfCtx, channelID, "", limit)
			if err != nil {
				return MessagePage{}, err
			}
			p.cache.PutMessages(channelID, page)
			return page, nil
		})
		if err != nil {
			return MessagePage{}, err
		}
		return v.(MessagePage), nil
	}
	page, err := b.ReadChannel(ctx, channelID, cursor, limit)
	if err != nil {
		return MessagePage{}, err
	}
	if cursor == "" {
		p.cache.PutMessages(channelID, page)
	}
	return page, nil
}

func (p *SlackPlugin) cachedReadThread(ctx context.Context, channelID, threadTS, cursor string, limit int, refresh bool) (MessagePage, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return MessagePage{}, fmt.Errorf("Slack 未配置")
	}
	if cursor == "" && !refresh {
		if page, ok := p.cache.GetThread(channelID, threadTS); ok {
			return page, nil
		}
		v, err := p.doSingleflight(ctx, "thr:"+strings.ToLower(channelID)+":"+threadTS, func(sfCtx context.Context) (any, error) {
			if page, ok := p.cache.GetThread(channelID, threadTS); ok {
				return page, nil
			}
			page, err := b.ReadThread(sfCtx, channelID, threadTS, "", limit)
			if err != nil {
				return MessagePage{}, err
			}
			p.cache.PutThread(channelID, threadTS, page)
			return page, nil
		})
		if err != nil {
			return MessagePage{}, err
		}
		return v.(MessagePage), nil
	}
	page, err := b.ReadThread(ctx, channelID, threadTS, cursor, limit)
	if err != nil {
		return MessagePage{}, err
	}
	if cursor == "" {
		p.cache.PutThread(channelID, threadTS, page)
	}
	return page, nil
}

func (p *SlackPlugin) cachedSearch(ctx context.Context, query string, limit int, refresh bool) (SearchPage, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return SearchPage{}, fmt.Errorf("Slack 未配置")
	}
	if !refresh {
		if page, ok := p.cache.GetSearch(query); ok {
			return page, nil
		}
		key := "search:" + strings.ToLower(strings.TrimSpace(query))
		v, err := p.doSingleflight(ctx, key, func(sfCtx context.Context) (any, error) {
			if page, ok := p.cache.GetSearch(query); ok {
				return page, nil
			}
			page, err := b.SearchMessages(sfCtx, query, limit)
			if err != nil {
				return SearchPage{}, err
			}
			p.cache.PutSearch(query, page)
			return page, nil
		})
		if err != nil {
			return SearchPage{}, err
		}
		return v.(SearchPage), nil
	}
	page, err := b.SearchMessages(ctx, query, limit)
	if err != nil {
		return SearchPage{}, err
	}
	p.cache.PutSearch(query, page)
	return page, nil
}
