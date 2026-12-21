package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const (
	// DefaultOAuthProxyURL is Gode's official stateless Cloudflare Worker that holds the
	// Atlassian 3LO client_secret and performs /token/exchange & /token/refresh without storing user tokens.
	DefaultOAuthProxyURL = "https://gode-atlassian-oauth.banmashushu.workers.dev"

	defaultOAuthAuthorizeURL = "https://auth.atlassian.com/authorize"
	defaultOAuthTokenURL     = "https://auth.atlassian.com/oauth/token"
	defaultAtlassianAPIBase  = "https://api.atlassian.com"
	defaultOAuthCallbackPort = "41923"

	// Atlassian Cloud OAuth 2.0 (3LO) scopes covering Jira v3 + Confluence v2 + offline refresh.
	defaultOAuthScopes = "offline_access read:jira-user read:jira-work write:jira-work " +
		"read:confluence-content.all read:confluence-space.summary search:confluence " +
		"read:page:confluence read:space:confluence read:attachment:confluence"
)

type oauthProxyConfig struct {
	ClientID     string `json:"clientId"`
	AuthorizeURL string `json:"authorizeUrl,omitempty"`
	Scopes       string `json:"scopes,omitempty"`
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	TokenType    string `json:"token_type"`
	Error        string `json:"error,omitempty"`
	ErrorDesc    string `json:"error_description,omitempty"`
}

// AccessibleResource is returned by GET https://api.atlassian.com/oauth/token/accessible-resources.
type AccessibleResource struct {
	ID     string   `json:"id"`
	URL    string   `json:"url"`
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
}

type pendingOAuthSession struct {
	cancel context.CancelFunc
	srv    *http.Server
}

func (p *AtlassianPlugin) cancelPendingOAuth() {
	p.oauthMu.Lock()
	sess := p.pendingOAuth
	p.pendingOAuth = nil
	p.oauthMu.Unlock()
	if sess != nil {
		sess.cancel()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = sess.srv.Shutdown(shutdownCtx)
	}
}

func (p *AtlassianPlugin) effectiveOAuthProxyURL() string {
	p.mu.RLock()
	proxy := strings.TrimSpace(p.oauthProxyURL)
	p.mu.RUnlock()
	return resolveOAuthProxyURL(proxy)
}

func resolveOAuthProxyURL(proxy string) string {
	if proxy != "" {
		return strings.TrimRight(proxy, "/")
	}
	if env := strings.TrimSpace(os.Getenv("GODE_ATLASSIAN_OAUTH_PROXY_URL")); env != "" {
		return strings.TrimRight(env, "/")
	}
	return DefaultOAuthProxyURL
}

func (p *AtlassianPlugin) effectiveAPIBase() string {
	p.mu.RLock()
	base := strings.TrimSpace(p.oauthAPIBase)
	p.mu.RUnlock()
	if base != "" {
		return strings.TrimRight(base, "/")
	}
	return defaultAtlassianAPIBase
}

func (p *AtlassianPlugin) fetchProxyConfig(ctx context.Context, proxyURL string) (oauthProxyConfig, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(proxyURL, "/")+"/config", nil)
	if err != nil {
		return oauthProxyConfig{}, err
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return oauthProxyConfig{}, fmt.Errorf("连接 OAuth 代理 (%s) 失败：%w", proxyURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return oauthProxyConfig{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return oauthProxyConfig{}, fmt.Errorf("OAuth 代理返回 %d：%s", resp.StatusCode, truncateRunes(strings.TrimSpace(string(body)), 200))
	}
	var cfg oauthProxyConfig
	if err := json.Unmarshal(body, &cfg); err != nil {
		return oauthProxyConfig{}, fmt.Errorf("解析 OAuth 代理配置失败：%w", err)
	}
	if strings.TrimSpace(cfg.ClientID) == "" {
		return oauthProxyConfig{}, errors.New("OAuth 代理尚未配置 ATLASSIAN_CLIENT_ID")
	}
	if strings.TrimSpace(cfg.AuthorizeURL) == "" {
		cfg.AuthorizeURL = defaultOAuthAuthorizeURL
	}
	if strings.TrimSpace(cfg.Scopes) == "" {
		cfg.Scopes = defaultOAuthScopes
	}
	return cfg, nil
}

// startOAuthLogin starts a local loopback HTTP callback server, constructs the Atlassian Cloud
// 3LO authorization URL, and returns it so Gode opens the user's default browser.
func (p *AtlassianPlugin) startOAuthLogin(ctx context.Context) (authorizeURL string, redirectURI string, err error) {
	p.mu.RLock()
	directClientID := strings.TrimSpace(p.oauthClientID)
	directClientSecret := strings.TrimSpace(p.oauthClientSecret)
	cbPort := strings.TrimSpace(p.oauthCallbackPort)
	preferredSite := strings.TrimSpace(p.siteURL)
	p.mu.RUnlock()

	if cbPort == "" {
		cbPort = defaultOAuthCallbackPort
	}
	proxyURL := p.effectiveOAuthProxyURL()

	var authCfg oauthProxyConfig
	useDirect := directClientID != "" && directClientSecret != ""
	if useDirect {
		authCfg = oauthProxyConfig{
			ClientID:     directClientID,
			AuthorizeURL: defaultOAuthAuthorizeURL,
			Scopes:       defaultOAuthScopes,
		}
	} else {
		authCfg, err = p.fetchProxyConfig(ctx, proxyURL)
		if err != nil {
			return "", "", fmt.Errorf("%w（你也可以在插件配置中切换到「API Token」模式，或填写自建 OAuth Proxy URL）", err)
		}
	}

	// Cancel any previously pending login flow before binding the loopback port.
	p.cancelPendingOAuth()

	ln, err := net.Listen("tcp", "127.0.0.1:"+cbPort)
	if err != nil {
		return "", "", fmt.Errorf("无法监听本地回调端口 127.0.0.1:%s (%v)，请关闭占用该端口的程序或调整回调端口", cbPort, err)
	}
	actualAddr := ln.Addr().String()
	redirectURI = "http://" + actualAddr + "/callback"

	nonceBytes := make([]byte, 32)
	if _, err := rand.Read(nonceBytes); err != nil {
		_ = ln.Close()
		return "", "", err
	}
	state := base64.RawURLEncoding.EncodeToString(nonceBytes)

	q := url.Values{}
	q.Set("audience", "api.atlassian.com")
	q.Set("client_id", authCfg.ClientID)
	q.Set("scope", authCfg.Scopes)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("response_type", "code")
	q.Set("prompt", "consent")
	authorizeURL = strings.TrimRight(authCfg.AuthorizeURL, "?") + "?" + q.Encode()

	flowCtx, flowCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	mux := http.NewServeMux()
	var once sync.Once
	var srv *http.Server

	finishServer := func() {
		go func() {
			time.Sleep(400 * time.Millisecond)
			p.oauthMu.Lock()
			if p.pendingOAuth != nil && p.pendingOAuth.srv == srv {
				p.pendingOAuth = nil
			}
			p.oauthMu.Unlock()
			flowCancel()
			shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(shCtx)
		}()
	}

	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
			desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
			msg := errParam
			if desc != "" {
				msg += ": " + desc
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderOAuthResultHTML(false, "Atlassian 授权已取消或失败", msg))
			p.notifyHost("warn", "Atlassian OAuth 登录未完成："+msg)
			once.Do(finishServer)
			return
		}
		gotState := r.URL.Query().Get("state")
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderOAuthResultHTML(false, "安全校验失败", "OAuth state 参数不匹配，请回到 Gode 重新发起登录。"))
			return
		}
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		if code == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderOAuthResultHTML(false, "缺少授权码", "回调请求未包含 authorization code。"))
			return
		}

		// Handle each valid callback at most once.
		handled := false
		once.Do(func() {
			handled = true
			defer finishServer()
			exCtx, cancel := context.WithTimeout(flowCtx, 30*time.Second)
			defer cancel()

			tok, err := exchangeOAuthCode(exCtx, proxyURL, directClientID, directClientSecret, useDirect, code, redirectURI)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, renderOAuthResultHTML(false, "换取访问令牌失败", err.Error()))
				p.notifyHost("error", "Atlassian OAuth 换取令牌失败："+err.Error())
				return
			}
			expiresAt := time.Now().Add(time.Duration(maxInt(tok.ExpiresIn, 300)) * time.Second)
			apiBase := p.effectiveAPIBase()
			resources, err := fetchAccessibleResources(exCtx, apiBase, tok.AccessToken)
			if err != nil || len(resources) == 0 {
				errMsg := "当前 Atlassian 账号下未检测到可访问的 Jira / Confluence Cloud 站点"
				if err != nil {
					errMsg = err.Error()
				}
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, renderOAuthResultHTML(false, "未找到可用站点", errMsg))
				p.notifyHost("error", "Atlassian OAuth 获取站点失败："+errMsg)
				return
			}
			chosen := pickAccessibleResource(resources, preferredSite)

			// Fetch account display name (best-effort).
			accountName := chosen.Name
			probeClient := NewOAuthCloudClient(OAuthClientOptions{
				SiteURL:      chosen.URL,
				CloudID:      chosen.ID,
				APIBaseURL:   apiBase,
				AccessToken:  tok.AccessToken,
				RefreshToken: tok.RefreshToken,
				ExpiresAt:    expiresAt,
				ProxyURL:     proxyURL,
				ClientID:     directClientID,
				ClientSecret: directClientSecret,
				OnRefreshed:  p.onOAuthTokensRefreshed,
			})
			profile := rand.Text()
			if me, err := probeClient.Myself(exCtx); err == nil {
				if me.AccountID != "" {
					profile = profileHash(me.AccountID)
				}
				if strings.TrimSpace(me.DisplayName) != "" {
					accountName = me.DisplayName
				}
			}

			// Commit to in-memory plugin state immediately.
			p.mu.Lock()
			p.authMode = AuthModeOAuth2
			p.siteURL = chosen.URL
			p.cloudID = chosen.ID
			p.account = accountName
			p.oauthAccessToken = tok.AccessToken
			p.oauthRefreshToken = tok.RefreshToken
			p.oauthExpiresAt = expiresAt
			p.client = probeClient
			p.oauthProfile = profile
			p.bindSidebarLocked()
			p.mu.Unlock()

			// Persist tokens into OS Keychain & site metadata into settings.json via host.
			connected := true
			statusText := "OAuth · " + accountName
			persist := godeplugin.HostPersistStateParams{
				Config: map[string]string{
					"authMode":         AuthModeOAuth2,
					"siteURL":          chosen.URL,
					"oauthCloudId":     chosen.ID,
					"oauthExpiresAt":   expiresAt.UTC().Format(time.RFC3339),
					"oauthAccountName": accountName,
					"oauthProfile":     profile,
				},
				Secrets: map[string]string{
					"oauthAccessToken": tok.AccessToken,
				},
				StatusText:   statusText,
				Connected:    &connected,
				RefreshViews: true,
			}
			if tok.RefreshToken != "" {
				persist.Secrets["oauthRefreshToken"] = tok.RefreshToken
			}
			p.persistHostState(persist)
			p.notifyHost("ok", fmt.Sprintf("Atlassian OAuth 登录成功：%s（%s）", accountName, chosen.Name))
			_, _ = io.WriteString(w, renderOAuthResultHTML(true,
				"Atlassian 登录成功",
				fmt.Sprintf("已连接到 %s（%s），现在可以关闭此页面并返回 Gode。", chosen.Name, chosen.URL)))
		})
		if !handled {
			_, _ = io.WriteString(w, renderOAuthResultHTML(true, "授权已处理", "请返回 Gode 查看最新状态。"))
		}
	})

	srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	p.oauthMu.Lock()
	p.pendingOAuth = &pendingOAuthSession{cancel: flowCancel, srv: srv}
	p.oauthMu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			p.notifyHost("error", "OAuth 本地回调服务异常："+serveErr.Error())
		}
	}()
	go func() {
		<-flowCtx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
		p.oauthMu.Lock()
		if p.pendingOAuth != nil && p.pendingOAuth.srv == srv {
			p.pendingOAuth = nil
		}
		p.oauthMu.Unlock()
	}()

	return authorizeURL, redirectURI, nil
}

func exchangeOAuthCode(ctx context.Context, proxyURL, clientID, clientSecret string, useDirect bool, code, redirectURI string) (oauthTokenResponse, error) {
	if useDirect {
		payload := map[string]string{
			"grant_type":    "authorization_code",
			"client_id":     clientID,
			"client_secret": clientSecret,
			"code":          code,
			"redirect_uri":  redirectURI,
		}
		return postOAuthToken(ctx, defaultOAuthTokenURL, payload)
	}
	payload := map[string]string{
		"code":         code,
		"redirect_uri": redirectURI,
	}
	return postOAuthToken(ctx, strings.TrimRight(proxyURL, "/")+"/token/exchange", payload)
}

func refreshOAuthTokenRequest(ctx context.Context, proxyURL, clientID, clientSecret, refreshToken string) (oauthTokenResponse, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return oauthTokenResponse{}, errors.New("缺少 OAuth refresh_token，请重新登录 Atlassian 账号")
	}
	if strings.TrimSpace(clientID) != "" && strings.TrimSpace(clientSecret) != "" {
		payload := map[string]string{
			"grant_type":    "refresh_token",
			"client_id":     clientID,
			"client_secret": clientSecret,
			"refresh_token": refreshToken,
		}
		return postOAuthToken(ctx, defaultOAuthTokenURL, payload)
	}
	if strings.TrimSpace(proxyURL) == "" {
		proxyURL = DefaultOAuthProxyURL
	}
	payload := map[string]string{
		"refresh_token": refreshToken,
	}
	return postOAuthToken(ctx, strings.TrimRight(proxyURL, "/")+"/token/refresh", payload)
}

func postOAuthToken(ctx context.Context, endpoint string, payload map[string]string) (oauthTokenResponse, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return oauthTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return oauthTokenResponse{}, err
	}
	var out oauthTokenResponse
	_ = json.Unmarshal(respBytes, &out)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := out.ErrorDesc
		if msg == "" {
			msg = out.Error
		}
		if msg == "" {
			msg = truncateRunes(strings.TrimSpace(string(respBytes)), 240)
		}
		return oauthTokenResponse{}, fmt.Errorf("OAuth 令牌接口返回 %d：%s", resp.StatusCode, msg)
	}
	if strings.TrimSpace(out.AccessToken) == "" {
		return oauthTokenResponse{}, errors.New("OAuth 令牌响应缺少 access_token")
	}
	return out, nil
}

func fetchAccessibleResources(ctx context.Context, apiBase, accessToken string) ([]AccessibleResource, error) {
	u := strings.TrimRight(apiBase, "/") + "/oauth/token/accessible-resources"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("获取可访问站点失败 (%d): %s", resp.StatusCode, truncateRunes(string(body), 240))
	}
	var resources []AccessibleResource
	if err := json.Unmarshal(body, &resources); err != nil {
		return nil, fmt.Errorf("解析可访问站点列表失败: %w", err)
	}
	return resources, nil
}

func pickAccessibleResource(resources []AccessibleResource, preferredSiteURL string) AccessibleResource {
	if len(resources) == 0 {
		return AccessibleResource{}
	}
	pref := strings.TrimRight(strings.ToLower(strings.TrimSpace(preferredSiteURL)), "/")
	if pref != "" {
		for _, r := range resources {
			if strings.TrimRight(strings.ToLower(strings.TrimSpace(r.URL)), "/") == pref {
				return r
			}
		}
	}
	return resources[0]
}

func renderOAuthResultHTML(ok bool, title, detail string) string {
	accent := "#16a34a"
	icon := "✓"
	if !ok {
		accent = "#dc2626"
		icon = "!"
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-Hans"><head><meta charset="utf-8"><title>%s - Gode</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;background:#0f172a;color:#e2e8f0}
.card{max-width:440px;padding:28px 32px;border-radius:14px;background:#1e293b;border:1px solid #334155;box-shadow:0 18px 40px rgba(0,0,0,.35);text-align:center}
.badge{width:46px;height:46px;border-radius:50%%;background:%s;color:#fff;font-size:24px;font-weight:700;display:inline-flex;align-items:center;justify-content:center;margin-bottom:14px}
h1{margin:0 0 8px;font-size:18px;color:#f8fafc}
p{margin:0;font-size:13.5px;line-height:1.6;color:#94a3b8;word-break:break-word}
</style></head><body><div class="card"><div class="badge">%s</div><h1>%s</h1><p>%s</p></div></body></html>`,
		html.EscapeString(title), accent, icon, html.EscapeString(title), html.EscapeString(detail))
}

func (p *AtlassianPlugin) buildSwitchSitePrompt(ctx context.Context) (godeplugin.ActionExecuteResult, error) {
	cl, _, _ := p.getClient()
	if cl == nil || cl.AuthMode != AuthModeOAuth2 || !cl.Configured() {
		return godeplugin.ActionExecuteResult{
			Toast:     "请先完成 Atlassian OAuth 2.0 登录",
			ToastTone: "warn",
		}, nil
	}
	tok, err := cl.ensureAccessToken(ctx, false, "")
	if err != nil {
		return godeplugin.ActionExecuteResult{Toast: err.Error(), ToastTone: "error"}, nil
	}
	resources, err := fetchAccessibleResources(ctx, p.effectiveAPIBase(), tok)
	if err != nil {
		return godeplugin.ActionExecuteResult{Toast: err.Error(), ToastTone: "error"}, nil
	}
	if len(resources) == 0 {
		return godeplugin.ActionExecuteResult{Toast: "未找到可切换的 Atlassian Cloud 站点", ToastTone: "warn"}, nil
	}
	opts := make([]string, 0, len(resources))
	def := ""
	p.mu.RLock()
	curID := p.cloudID
	p.mu.RUnlock()
	for _, r := range resources {
		label := fmt.Sprintf("%s | %s | %s", r.Name, r.URL, r.ID)
		opts = append(opts, label)
		if r.ID == curID {
			def = label
		}
	}
	if def == "" {
		def = opts[0]
	}
	return godeplugin.ActionExecuteResult{
		OpenPromptForm: &godeplugin.PromptFormSpec{
			Title:          "切换 Atlassian Cloud 站点",
			Description:    "选择当前 OAuth 账号可访问的 Jira / Confluence 站点。",
			SubmitLabel:    "切换站点",
			SubmitActionID: "oauth_switch_site_submit",
			Fields: []godeplugin.PromptFormField{
				{Key: "site", Label: "目标站点", Type: "enum", Default: def, Options: opts, Required: true},
			},
		},
	}, nil
}

func (p *AtlassianPlugin) submitSwitchSite(ctx context.Context, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	raw := strings.TrimSpace(params.FormValues["site"])
	parts := strings.Split(raw, " | ")
	if len(parts) < 3 {
		return godeplugin.ActionExecuteResult{Toast: "请选择有效的站点", ToastTone: "warn"}, nil
	}
	name, siteURL, cloudID := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
	p.mu.Lock()
	p.siteURL = siteURL
	p.cloudID = cloudID
	if p.client != nil && p.client.AuthMode == AuthModeOAuth2 {
		// Keep in-flight requests and their cached documents scoped to the old site.
		old := p.client
		old.oauthMu.Lock()
		p.client = NewOAuthCloudClient(OAuthClientOptions{
			SiteURL: siteURL, CloudID: cloudID, APIBaseURL: old.APIBaseURL,
			AccessToken: old.accessToken, RefreshToken: old.refreshToken, ExpiresAt: old.expiresAt,
			ProxyURL: old.OAuthProxyURL, ClientID: old.OAuthClientID, ClientSecret: old.OAuthClientSecret,
			OnRefreshed: old.OnTokenRefreshed,
		})
		old.oauthMu.Unlock()
		p.bindSidebarLocked()
	}
	p.mu.Unlock()
	p.resetWorkloadSessions(ctx)
	p.persistHostState(godeplugin.HostPersistStateParams{
		Config: map[string]string{
			"siteURL":      siteURL,
			"oauthCloudId": cloudID,
		},
		RefreshViews: true,
	})
	return godeplugin.ActionExecuteResult{
		Toast:       fmt.Sprintf("已切换至站点：%s (%s)", name, siteURL),
		ToastTone:   "ok",
		RefreshView: true,
	}, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
