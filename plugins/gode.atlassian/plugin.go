package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const pluginID = "gode.atlassian"

var jiraKeyExactRe = regexp.MustCompile(`^[A-Z][A-Z0-9]+-\d+$`)

// AtlassianPlugin implements godeplugin.Handler for Atlassian Cloud (Jira v3 + Confluence v2).
type AtlassianPlugin struct {
	godeplugin.BaseHandler

	mu                sync.RWMutex
	server            *godeplugin.Server
	hasEvents         bool
	hasAction         bool
	hasWidgetsPanel   bool
	hasTabsClose      bool
	client            *CloudClient
	authMode          string
	siteURL           string
	cloudID           string
	defaultJQL        string
	spaceKey          string
	branchTemplate    string
	workloadConfig    workloadConfig
	locale            string
	account           string
	oauthProxyURL     string
	oauthClientID     string
	oauthClientSecret string
	oauthCallbackPort string
	oauthAPIBase      string
	oauthAccessToken  string
	oauthRefreshToken string
	oauthExpiresAt    time.Time

	oauthMu      sync.Mutex
	pendingOAuth *pendingOAuthSession

	sidebarWrite sync.Mutex
	profiles     map[string]string
	oauthProfile string

	workspaceMu          sync.Mutex
	workspaceTarget      string
	workspaceTargetTab   string
	workspaceSessions    map[string]*jiraWorkspaceSession
	workloadTargetPeriod string
	workloadTargetDate   string
	workloadSessions     map[string]*workloadPanelSession
}

const defaultJiraJQL = "assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC"

func NewAtlassianPlugin() *AtlassianPlugin {
	return &AtlassianPlugin{
		authMode:   AuthModeOAuth2,
		defaultJQL: defaultJiraJQL,
		locale:     "zh-Hans",
	}
}

func (p *AtlassianPlugin) SetServer(s *godeplugin.Server) {
	p.mu.Lock()
	p.server = s
	p.mu.Unlock()
}

func (p *AtlassianPlugin) eventsEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.server != nil && p.hasEvents
}

func (p *AtlassianPlugin) actionEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hasAction
}

func (p *AtlassianPlugin) widgetsPanelEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hasWidgetsPanel
}

func (p *AtlassianPlugin) tabsCloseEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.hasTabsClose
}

func (p *AtlassianPlugin) notifyHost(level, message string) {
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	if srv != nil {
		_ = srv.Notify(level, message)
	}
}

func (p *AtlassianPlugin) persistHostState(st godeplugin.HostPersistStateParams) {
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	if srv != nil {
		_ = srv.PersistState(st)
	}
}

func (p *AtlassianPlugin) onOAuthTokensRefreshed(accessToken, refreshToken string, expiresAt time.Time) {
	p.mu.Lock()
	p.oauthAccessToken = accessToken
	if refreshToken != "" {
		p.oauthRefreshToken = refreshToken
	}
	p.oauthExpiresAt = expiresAt
	account := p.account
	p.mu.Unlock()

	connected := true
	persist := godeplugin.HostPersistStateParams{
		Config: map[string]string{
			"oauthExpiresAt": expiresAt.UTC().Format(time.RFC3339),
		},
		Secrets: map[string]string{
			"oauthAccessToken": accessToken,
		},
		Connected: &connected,
	}
	if refreshToken != "" {
		persist.Secrets["oauthRefreshToken"] = refreshToken
	}
	if account != "" {
		persist.StatusText = "OAuth · " + account
	}
	p.persistHostState(persist)
}

func (p *AtlassianPlugin) applyConfig(cfg, sec map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	site := strings.TrimSpace(cfg["siteURL"])
	email := strings.TrimSpace(cfg["email"])
	token := strings.TrimSpace(sec["apiToken"])
	cloudID := strings.TrimSpace(cfg["oauthCloudId"])
	proxyURL := strings.TrimSpace(cfg["oauthProxyURL"])
	clientID := strings.TrimSpace(cfg["oauthClientId"])
	clientSecret := strings.TrimSpace(sec["oauthClientSecret"])
	cbPort := strings.TrimSpace(cfg["oauthCallbackPort"])
	apiBase := strings.TrimSpace(cfg["oauthAPIBase"])
	accToken := strings.TrimSpace(sec["oauthAccessToken"])
	refToken := strings.TrimSpace(sec["oauthRefreshToken"])
	if accName := strings.TrimSpace(cfg["oauthAccountName"]); accName != "" {
		p.account = accName
	}
	var expiresAt time.Time
	if rawExp := strings.TrimSpace(cfg["oauthExpiresAt"]); rawExp != "" {
		if ts, err := time.Parse(time.RFC3339, rawExp); err == nil {
			expiresAt = ts
		}
	}

	mode := strings.ToLower(strings.TrimSpace(cfg["authMode"]))
	if mode == "" {
		// Backwards compatibility: if API Token fields are filled and OAuth tokens are absent, use api_token.
		if site != "" && email != "" && token != "" && accToken == "" && refToken == "" {
			mode = AuthModeAPIToken
		} else {
			mode = AuthModeOAuth2
		}
	}

	p.authMode = mode
	p.siteURL = site
	p.cloudID = cloudID
	p.oauthProxyURL = proxyURL
	p.oauthClientID = clientID
	p.oauthClientSecret = clientSecret
	p.oauthCallbackPort = cbPort
	p.oauthAPIBase = apiBase
	p.oauthAccessToken = accToken
	p.oauthRefreshToken = refToken
	p.oauthExpiresAt = expiresAt

	if jql := strings.TrimSpace(cfg["defaultJQL"]); jql != "" {
		p.defaultJQL = jql
	} else {
		p.defaultJQL = defaultJiraJQL
	}
	p.spaceKey = strings.TrimSpace(cfg["confluenceSpaceKey"])
	p.branchTemplate = strings.TrimSpace(cfg["branchTemplate"])
	p.workloadConfig = parseWorkloadConfig(cfg)

	if mode == AuthModeOAuth2 {
		p.client = NewOAuthCloudClient(OAuthClientOptions{
			SiteURL:      site,
			CloudID:      cloudID,
			APIBaseURL:   apiBase,
			AccessToken:  accToken,
			RefreshToken: refToken,
			ExpiresAt:    expiresAt,
			ProxyURL:     resolveOAuthProxyURL(proxyURL),
			ClientID:     clientID,
			ClientSecret: clientSecret,
			OnRefreshed:  p.onOAuthTokensRefreshed,
		})
	} else {
		p.client = NewCloudClient(site, email, token)
	}
	p.restoreSidebarLocked(cfg)
}

func (p *AtlassianPlugin) Shutdown(ctx context.Context) error {
	p.cancelPendingOAuth()
	p.workspaceMu.Lock()
	sessions := make([]*jiraWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceSessions = nil
	wlSessions := make([]*workloadPanelSession, 0, len(p.workloadSessions))
	for _, ws := range p.workloadSessions {
		wlSessions = append(wlSessions, ws)
	}
	p.workloadSessions = nil
	p.workspaceMu.Unlock()
	for _, s := range sessions {
		_ = s.Close(ctx)
	}
	for _, ws := range wlSessions {
		_ = ws.Close(ctx)
	}
	return nil
}

func (p *AtlassianPlugin) getClient() (*CloudClient, string, string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.client, p.defaultJQL, p.spaceKey
}

func (p *AtlassianPlugin) Initialize(_ context.Context, params godeplugin.InitParams) (godeplugin.InitResult, error) {
	negotiated := godeplugin.NegotiateCapabilities(params.HostCapabilities, []string{godeplugin.CapabilityEvents, godeplugin.CapabilityAction})
	p.mu.Lock()
	if params.Locale != "" {
		p.locale = params.Locale
	}
	p.hasEvents = slices.Contains(negotiated, godeplugin.CapabilityEvents)
	p.hasAction = slices.Contains(negotiated, godeplugin.CapabilityAction)
	p.hasWidgetsPanel = slices.Contains(params.HostCapabilities, godeplugin.CapabilitySurface) &&
		slices.Contains(params.HostCapabilities, godeplugin.CapabilityPanel) &&
		slices.Contains(params.HostCapabilities, godeplugin.CapabilityProviders) &&
		slices.Contains(params.HostCapabilities, godeplugin.CapabilityNative) &&
		slices.Contains(params.HostCapabilities, godeplugin.CapabilityWidgets) &&
		slices.Contains(params.HostCapabilities, godeplugin.CapabilityCanvas)
	p.hasTabsClose = slices.Contains(params.HostCapabilities, godeplugin.CapabilityTabsClose)
	p.mu.Unlock()
	p.applyConfig(params.Config, params.Secrets)
	cl, _, _ := p.getClient()
	p.mu.RLock()
	mode := p.authMode
	account := p.account
	p.mu.RUnlock()
	status := "未登录"
	connected := false
	if cl != nil && cl.Configured() {
		connected = true
		if mode == AuthModeOAuth2 {
			if account != "" {
				status = "OAuth · " + account
			} else {
				status = "OAuth 已登录"
			}
		} else {
			status = "已配置"
		}
	}
	return godeplugin.InitResult{
		Name:            "Atlassian Cloud (Confluence & Jira)",
		Version:         "0.4.6",
		ProtocolVersion: godeplugin.ProtocolVersion,
		Capabilities:    negotiated,
		StatusText:      status,
		Connected:       connected,
	}, nil
}

func (p *AtlassianPlugin) ConfigChanged(ctx context.Context, params godeplugin.ConfigChangedParams) error {
	p.applyConfig(params.Config, params.Secrets)
	p.resetWorkloadSessions(ctx)
	return nil
}

func (p *AtlassianPlugin) TestConnection(ctx context.Context) (godeplugin.TestConnectionResult, error) {
	cl, _, _ := p.getClient()
	if cl == nil || !cl.Configured() {
		p.mu.RLock()
		mode := p.authMode
		p.mu.RUnlock()
		if mode == AuthModeOAuth2 {
			return godeplugin.TestConnectionResult{
				OK:      false,
				Message: "尚未完成 OAuth 登录，请点击上方「使用 Atlassian 账号登录 (OAuth 2.0)」按钮",
			}, nil
		}
		return godeplugin.TestConnectionResult{
			OK:      false,
			Message: "请填写站点地址、邮箱和 API Token",
		}, nil
	}
	user, jiraErr := cl.Myself(ctx)
	spaces, confErr := cl.ListConfluenceSpaces(ctx, 1)
	if jiraErr != nil && confErr != nil {
		return godeplugin.TestConnectionResult{
			OK:      false,
			Message: fmt.Sprintf("连接失败：Jira (%v)；Confluence (%v)", jiraErr, confErr),
		}, nil
	}
	if jiraErr != nil {
		return godeplugin.TestConnectionResult{
			OK:      true,
			Message: fmt.Sprintf("Confluence 已连接（%d+ 个空间），但 Jira 校验失败：%v", len(spaces), jiraErr),
		}, nil
	}
	p.mu.Lock()
	p.account = user.DisplayName
	p.mu.Unlock()
	if confErr != nil {
		return godeplugin.TestConnectionResult{
			OK:      true,
			Account: user.DisplayName,
			Message: fmt.Sprintf("Jira 已连接（%s），但 Confluence 校验失败：%v", user.DisplayName, confErr),
		}, nil
	}
	return godeplugin.TestConnectionResult{
		OK:      true,
		Account: user.DisplayName,
		Message: fmt.Sprintf("连接成功：%s（Jira + Confluence 可用，检测到 %d+ 个空间）", user.DisplayName, len(spaces)),
	}, nil
}

// ResolveAsset downloads authenticated Atlassian Cloud attachment images and
// returns base64 bytes for Gode's AssetCache and markdown.View LoadImage.
func (p *AtlassianPlugin) ResolveAsset(ctx context.Context, params godeplugin.AssetResolveParams) (godeplugin.AssetResolveResult, error) {
	cl, _, _ := p.getClient()
	if cl == nil || !cl.Configured() {
		return godeplugin.AssetResolveResult{}, fmt.Errorf("Atlassian Cloud 未配置")
	}
	u, err := url.Parse(strings.TrimSpace(params.URL))
	if err != nil {
		return godeplugin.AssetResolveResult{}, err
	}
	targetURL := params.URL
	if u.Scheme == "gode-asset" {
		if raw := strings.TrimSpace(u.Query().Get("url")); raw != "" {
			targetURL = raw
		}
	}
	data, mimeType, err := cl.DownloadMedia(ctx, targetURL)
	if err != nil {
		return godeplugin.AssetResolveResult{}, err
	}
	return godeplugin.AssetResolveResult{
		MimeType:   mimeType,
		DataBase64: base64.StdEncoding.EncodeToString(data),
	}, nil
}
