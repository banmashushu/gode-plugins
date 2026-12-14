package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestOAuth3LOLoginAutoRefreshAndMediaGateway(t *testing.T) {
	var refreshCount atomic.Int32
	var apiSrvURL string

	// Mock Atlassian API gateway (accessible-resources + /ex/jira/{cloudId} + /ex/confluence/{cloudId})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/oauth/token/accessible-resources":
			if auth != "Bearer tok-initial" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"cloud-xyz","url":"https://acme.atlassian.net","name":"Acme Cloud","scopes":["read:jira-work","read:confluence-content.all"]}]`))
		case "/ex/jira/cloud-xyz/rest/api/3/myself":
			// Simulate token expiry on tok-expired so 401 triggers automatic refresh!
			if auth == "Bearer tok-expired" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if auth != "Bearer tok-initial" && auth != "Bearer tok-refreshed" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accountId":"acc-1","displayName":"Zhang Chuan","emailAddress":"alice@acme.com"}`))
		case "/ex/confluence/cloud-xyz/wiki/api/v2/spaces":
			if auth != "Bearer tok-initial" && auth != "Bearer tok-refreshed" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":"sp1","key":"ENG","name":"Engineering"}]}`))
		case "/ex/confluence/cloud-xyz/wiki/download/arch.png":
			if auth != "Bearer tok-refreshed" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNG-OAUTH-BYTES"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()
	apiSrvURL = apiSrv.URL

	// Mock stateless Cloudflare Worker OAuth proxy (/config, /token/exchange, /token/refresh)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/config":
			_, _ = w.Write([]byte(`{"clientId":"pub-client-123","authorizeUrl":"https://auth.atlassian.com/authorize","scopes":"offline_access read:jira-work"}`))
		case "/token/exchange":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "auth-code-999" || !strings.HasPrefix(body["redirect_uri"], "http://127.0.0.1:") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok-initial","refresh_token":"ref-1","expires_in":3600,"token_type":"Bearer"}`))
		case "/token/refresh":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["refresh_token"] != "ref-1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			refreshCount.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"tok-refreshed","refresh_token":"ref-2","expires_in":3600,"token_type":"Bearer"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer proxySrv.Close()

	// Capture host/persistState notifications emitted by plugin server.
	var outBuf bytes.Buffer
	p := NewAtlassianPlugin()
	srv := godeplugin.NewServer(&outBuf, p)
	_ = srv

	ctx := context.Background()
	_, err := p.Initialize(ctx, godeplugin.InitParams{
		ProtocolVersion: godeplugin.ProtocolVersion,
		Config: map[string]string{
			"authMode":          AuthModeOAuth2,
			"oauthProxyURL":     proxySrv.URL,
			"oauthCallbackPort": "0", // ephemeral loopback port for test
			"oauthAPIBase":      apiSrvURL,
		},
	})
	if err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	// 1. Trigger OAuth login action -> returns Atlassian authorize URL with state & loopback redirect_uri.
	actRes, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "atlassian.oauthLogin"})
	if err != nil {
		t.Fatalf("oauthLogin action failed: %v", err)
	}
	authURL, err := url.Parse(actRes.OpenURL)
	if err != nil || authURL.Host != "auth.atlassian.com" {
		t.Fatalf("expected auth.atlassian.com authorize URL, got %q (err=%v)", actRes.OpenURL, err)
	}
	state := authURL.Query().Get("state")
	redirectURI := authURL.Query().Get("redirect_uri")
	if state == "" || !strings.HasPrefix(redirectURI, "http://127.0.0.1:") {
		t.Fatalf("invalid authorize params: state=%q redirect_uri=%q", state, redirectURI)
	}

	// 2. Reject forged CSRF state on callback.
	badResp, err := http.Get(redirectURI + "?code=auth-code-999&state=wrong-state")
	if err != nil {
		t.Fatalf("bad callback GET: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on CSRF state mismatch, got %d", badResp.StatusCode)
	}

	// 3. Deliver valid OAuth callback -> exchanges code via proxy, discovers cloudId, persists secrets.
	okResp, err := http.Get(redirectURI + "?code=auth-code-999&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatalf("valid callback GET: %v", err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid OAuth callback, got %d", okResp.StatusCode)
	}

	// 4. Verify TestConnection works immediately using discovered cloudId & OAuth Bearer token.
	connRes, err := p.TestConnection(ctx)
	if err != nil || !connRes.OK || !strings.Contains(connRes.Message, "Zhang Chuan") {
		t.Fatalf("expected OAuth TestConnection success, got ok=%v msg=%q err=%v", connRes.OK, connRes.Message, err)
	}
	// Verify host/persistState notification was written containing rotated secrets & cloudId.
	if !strings.Contains(outBuf.String(), `"host/persistState"`) || !strings.Contains(outBuf.String(), `"cloud-xyz"`) {
		t.Fatalf("expected host/persistState notification with cloud-xyz, got: %s", outBuf.String())
	}

	// 5. Simulate expired access token -> verify automatic refresh rotation on 401 & media gateway rewrite.
	cl, _, _ := p.getClient()
	cl.oauthMu.Lock()
	cl.accessToken = "tok-expired"
	cl.expiresAt = time.Now().Add(time.Hour) // force 401 reactive refresh path
	cl.oauthMu.Unlock()

	me, err := cl.Myself(ctx)
	if err != nil || me.DisplayName != "Zhang Chuan" {
		t.Fatalf("expected 401 auto-refresh Myself success, got me=%+v err=%v", me, err)
	}
	if refreshCount.Load() != 1 {
		t.Fatalf("expected exactly 1 refresh call, got %d", refreshCount.Load())
	}

	// 6. Verify Confluence site attachment URL is rewritten to /ex/confluence/{cloudId}/wiki/... and SSRF blocked.
	pngData, mime, err := cl.DownloadMedia(ctx, "https://acme.atlassian.net/wiki/download/arch.png")
	if err != nil || string(pngData) != "PNG-OAUTH-BYTES" || mime != "image/png" {
		t.Fatalf("OAuth DownloadMedia failed: data=%q mime=%q err=%v", string(pngData), mime, err)
	}
	if _, _, err := cl.DownloadMedia(ctx, "https://evil.example.com/wiki/download/arch.png"); err == nil {
		t.Fatal("expected OAuth DownloadMedia to reject cross-host SSRF URL")
	}

	// 7. Logout clears tokens cleanly.
	logoutRes, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "atlassian.oauthLogout"})
	if err != nil || !logoutRes.RefreshView {
		t.Fatalf("oauthLogout failed: res=%+v err=%v", logoutRes, err)
	}
	clAfter, _, _ := p.getClient()
	if clAfter.Configured() {
		t.Fatal("expected client to be unconfigured after oauthLogout")
	}
}

func TestOAuthProxyOnRestoreAndConfigChange(t *testing.T) {
	t.Setenv("GODE_ATLASSIAN_OAUTH_PROXY_URL", " https://team.example.test/proxy/ ")
	p := NewAtlassianPlugin()
	ctx := context.Background()
	if _, err := p.Initialize(ctx, godeplugin.InitParams{}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ setting, want string }{
		{"", "https://team.example.test/proxy"},
		{"https://explicit.example.test/", "https://explicit.example.test"},
		{" ", "https://team.example.test/proxy"},
	} {
		if tt.setting != "" {
			if err := p.ConfigChanged(ctx, godeplugin.ConfigChangedParams{Config: map[string]string{"oauthProxyURL": tt.setting}}); err != nil {
				t.Fatal(err)
			}
		}
		cl, _, _ := p.getClient()
		if cl.OAuthProxyURL != tt.want || p.effectiveOAuthProxyURL() != tt.want {
			t.Errorf("setting %q: login %q, refresh %q, want both %q", tt.setting, p.effectiveOAuthProxyURL(), cl.OAuthProxyURL, tt.want)
		}
	}
}
