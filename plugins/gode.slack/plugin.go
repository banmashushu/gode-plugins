package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const pluginVersion = "0.1.2"

// SlackPlugin implements godeplugin.Handler and godeplugin.Provider for Slack.
type SlackPlugin struct {
	godeplugin.BaseHandler

	mu          sync.RWMutex
	server      *godeplugin.Server
	backend     Backend
	backendMode string
	claudeBin   string
	claudeModel string
	slackToken  string
	slackBase   string
	pinned      map[string]bool
	cache       *slackCache
	account     AccountInfo
	locale      string

	workspaceMu       sync.Mutex
	workspaceTarget   string
	workspaceThreadTS string
	workspaceSessions map[string]*slackWorkspaceSession
}

func NewSlackPlugin() *SlackPlugin {
	return &SlackPlugin{
		backendMode: BackendModeClaudeRelay,
		claudeModel: "haiku",
		pinned:      map[string]bool{},
		cache:       newSlackCache(120 * time.Second),
		locale:      "zh-Hans",
	}
}

func (p *SlackPlugin) SetServer(s *godeplugin.Server) {
	p.mu.Lock()
	p.server = s
	p.mu.Unlock()
}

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

func parsePinnedList(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		p := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "#"))
		if p != "" {
			out[p] = true
		}
	}
	return out
}

func formatPinnedList(m map[string]bool) string {
	var list []string
	for k, ok := range m {
		if ok && k != "" {
			list = append(list, k)
		}
	}
	return strings.Join(list, ", ")
}

func (p *SlackPlugin) isPinned(ch Channel) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.pinned[strings.ToLower(ch.ID)] {
		return true
	}
	if p.pinned[strings.ToLower(ch.Name)] {
		return true
	}
	return false
}

func (p *SlackPlugin) togglePin(key string) bool {
	norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(key), "#"))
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
	serialized := formatPinnedList(p.pinned)
	p.mu.Unlock()

	p.persistHostState(godeplugin.HostPersistStateParams{
		Config:       map[string]string{"pinnedChannels": serialized},
		RefreshLocal: true,
		RefreshViews: true,
	})
	return nowPinned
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
	p.pinned = parsePinnedList(cfg["pinnedChannels"])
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
	b := p.getBackend()
	connected := b != nil && b.Configured()
	status := "未配置"
	if connected {
		status = b.StatusLabel()
	}
	return godeplugin.InitResult{
		Name:            "Slack",
		Version:         pluginVersion,
		ProtocolVersion: godeplugin.ProtocolVersion,
		Capabilities: []string{
			"sidebar",
			"documents",
			"actions",
			"mcp",
			"ai",
			"surface.providers/1",
		},
		StatusText: status,
		Connected:  connected,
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

// cachedListChannels returns channels from cache unless refresh or cursor pagination is requested.
func (p *SlackPlugin) cachedListChannels(ctx context.Context, types, cursor string, limit int, refresh bool) (ChannelPage, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return ChannelPage{}, fmt.Errorf("Slack 未配置")
	}
	cacheKey := types
	if cursor == "" && !refresh {
		if page, ok := p.cache.GetChannels(cacheKey); ok {
			return p.sortWithPinned(page), nil
		}
	}
	page, err := b.ListChannels(ctx, types, cursor, limit)
	if err != nil {
		return ChannelPage{}, err
	}
	if cursor == "" {
		p.cache.PutChannels(cacheKey, page)
	}
	return p.sortWithPinned(page), nil
}

func (p *SlackPlugin) sortWithPinned(page ChannelPage) ChannelPage {
	var pinned, rest []Channel
	for _, ch := range page.Channels {
		ch.Pinned = p.isPinned(ch)
		if ch.Pinned {
			pinned = append(pinned, ch)
		} else {
			rest = append(rest, ch)
		}
	}
	page.Channels = append(pinned, rest...)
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
	}
	page, err := b.SearchMessages(ctx, query, limit)
	if err != nil {
		return SearchPage{}, err
	}
	p.cache.PutSearch(query, page)
	return page, nil
}
