package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxMediaDownloadBytes = 10 << 20

	AuthModeOAuth2   = "oauth2"
	AuthModeAPIToken = "api_token"
)

// OAuthClientOptions constructs a CloudClient authenticated via Atlassian Cloud OAuth 2.0 (3LO).
type OAuthClientOptions struct {
	SiteURL      string
	CloudID      string
	APIBaseURL   string // defaults to https://api.atlassian.com
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	ProxyURL     string
	ClientID     string
	ClientSecret string
	OnRefreshed  func(accessToken, refreshToken string, expiresAt time.Time)
}

// CloudClient talks to Atlassian Cloud (Jira REST API v3 + Confluence REST API v2 + CQL Search)
// using either OAuth 2.0 (3LO) Bearer tokens or API Token Basic Auth.
type CloudClient struct {
	AuthMode string // AuthModeOAuth2 or AuthModeAPIToken
	SiteURL  string
	Email    string
	APIToken string

	// OAuth 2.0 (3LO) fields
	CloudID           string
	APIBaseURL        string
	OAuthProxyURL     string
	OAuthClientID     string
	OAuthClientSecret string
	OnTokenRefreshed  func(accessToken, refreshToken string, expiresAt time.Time)

	oauthMu      sync.Mutex
	accessToken  string
	refreshToken string
	expiresAt    time.Time

	HTTP      *http.Client
	documents contextDocuments
	sidebar   sidebarState
	jiraCache jiraCache
}

func normalizeSiteURL(siteURL string) string {
	site := strings.TrimRight(strings.TrimSpace(siteURL), "/")
	if site != "" && !strings.HasPrefix(site, "http://") && !strings.HasPrefix(site, "https://") {
		site = "https://" + site
	}
	// Users frequently paste https://<org>.atlassian.net/wiki; strip /wiki so both
	// Jira (/rest/api/3/...) and Confluence (/wiki/api/v2/...) resolve cleanly.
	if strings.HasSuffix(strings.ToLower(site), "/wiki") {
		site = strings.TrimRight(site[:len(site)-len("/wiki")], "/")
	}
	return site
}

func NewCloudClient(siteURL, email, apiToken string) *CloudClient {
	c := &CloudClient{
		AuthMode: AuthModeAPIToken,
		SiteURL:  normalizeSiteURL(siteURL),
		Email:    strings.TrimSpace(email),
		APIToken: strings.TrimSpace(apiToken),
	}
	c.initHTTP()
	return c
}

func NewOAuthCloudClient(opts OAuthClientOptions) *CloudClient {
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = defaultAtlassianAPIBase
	}
	c := &CloudClient{
		AuthMode:          AuthModeOAuth2,
		SiteURL:           normalizeSiteURL(opts.SiteURL),
		CloudID:           strings.TrimSpace(opts.CloudID),
		APIBaseURL:        apiBase,
		OAuthProxyURL:     strings.TrimRight(strings.TrimSpace(opts.ProxyURL), "/"),
		OAuthClientID:     strings.TrimSpace(opts.ClientID),
		OAuthClientSecret: strings.TrimSpace(opts.ClientSecret),
		OnTokenRefreshed:  opts.OnRefreshed,
		accessToken:       strings.TrimSpace(opts.AccessToken),
		refreshToken:      strings.TrimSpace(opts.RefreshToken),
		expiresAt:         opts.ExpiresAt,
	}
	c.initHTTP()
	return c
}

func (c *CloudClient) initHTTP() {
	c.HTTP = &http.Client{
		Timeout: 25 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !c.isAllowedAuthHost(req.URL) {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
}

func (c *CloudClient) apiBase() string {
	if c != nil && strings.TrimSpace(c.APIBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/")
	}
	return defaultAtlassianAPIBase
}

// isAllowedAuthHost enforces same-origin host matching so Basic or Bearer credentials
// can never be leaked to third-party or SSRF targets.
func (c *CloudClient) isAllowedAuthHost(u *url.URL) bool {
	if c == nil || u == nil {
		return false
	}
	if c.AuthMode == AuthModeOAuth2 {
		base, err := url.Parse(c.apiBase())
		if err != nil || base.Host == "" {
			return false
		}
		if !strings.EqualFold(u.Hostname(), base.Hostname()) {
			return false
		}
		if strings.EqualFold(base.Scheme, "https") && !strings.EqualFold(u.Scheme, "https") {
			return false
		}
		if c.CloudID != "" {
			jiraPrefix := "/ex/jira/" + c.CloudID + "/"
			confPrefix := "/ex/confluence/" + c.CloudID + "/"
			if !strings.HasPrefix(u.Path, jiraPrefix) && !strings.HasPrefix(u.Path, confPrefix) {
				return false
			}
		}
		return strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")
	}
	if c.SiteURL == "" {
		return false
	}
	base, err := url.Parse(c.SiteURL)
	if err != nil || base.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Hostname(), base.Hostname()) {
		return false
	}
	if strings.EqualFold(base.Scheme, "https") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")
}

func (c *CloudClient) isSiteHost(u *url.URL) bool {
	if c == nil || c.SiteURL == "" || u == nil {
		return false
	}
	base, err := url.Parse(c.SiteURL)
	if err != nil || base.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Hostname(), base.Hostname()) {
		return false
	}
	if strings.EqualFold(base.Scheme, "https") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")
}

func (c *CloudClient) Configured() bool {
	if c == nil {
		return false
	}
	if c.AuthMode == AuthModeOAuth2 {
		c.oauthMu.Lock()
		hasTok := c.accessToken != "" || c.refreshToken != ""
		c.oauthMu.Unlock()
		return c.CloudID != "" && hasTok
	}
	return c.SiteURL != "" && c.Email != "" && c.APIToken != ""
}

func (c *CloudClient) resolveAPIURL(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if c.AuthMode == AuthModeOAuth2 {
		if strings.HasPrefix(path, "/wiki/") || path == "/wiki" {
			return c.apiBase() + "/ex/confluence/" + c.CloudID + path
		}
		return c.apiBase() + "/ex/jira/" + c.CloudID + path
	}
	return c.SiteURL + path
}

// ensureAccessToken returns a valid OAuth access token, refreshing under oauthMu if needed.
// prevToken prevents duplicate concurrent refreshes when rotating refresh tokens.
func (c *CloudClient) ensureAccessToken(ctx context.Context, forceRefresh bool, prevToken string) (string, error) {
	c.oauthMu.Lock()
	defer c.oauthMu.Unlock()

	if !forceRefresh && c.accessToken != "" && (c.expiresAt.IsZero() || time.Now().Add(2*time.Minute).Before(c.expiresAt)) {
		return c.accessToken, nil
	}
	if forceRefresh && prevToken != "" && c.accessToken != "" && c.accessToken != prevToken {
		// Another goroutine already rotated the token while we waited for oauthMu.
		return c.accessToken, nil
	}
	if c.refreshToken == "" {
		if c.accessToken != "" && !forceRefresh {
			return c.accessToken, nil
		}
		return "", errors.New("OAuth 登录态已过期，请点击「使用 Atlassian 账号登录」重新授权")
	}

	tok, err := refreshOAuthTokenRequest(ctx, c.OAuthProxyURL, c.OAuthClientID, c.OAuthClientSecret, c.refreshToken)
	if err != nil {
		return "", err
	}
	c.accessToken = tok.AccessToken
	if strings.TrimSpace(tok.RefreshToken) != "" {
		c.refreshToken = strings.TrimSpace(tok.RefreshToken)
	}
	c.expiresAt = time.Now().Add(time.Duration(maxInt(tok.ExpiresIn, 300)) * time.Second)

	if c.OnTokenRefreshed != nil {
		go c.OnTokenRefreshed(c.accessToken, c.refreshToken, c.expiresAt)
	}
	return c.accessToken, nil
}

func (c *CloudClient) authHeader(ctx context.Context, forceRefresh bool, prevToken string) (header string, rawToken string, err error) {
	if c.AuthMode == AuthModeOAuth2 {
		tok, err := c.ensureAccessToken(ctx, forceRefresh, prevToken)
		if err != nil {
			return "", "", err
		}
		return "Bearer " + tok, tok, nil
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(c.Email+":"+c.APIToken)), "", nil
}

func (c *CloudClient) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	if !c.Configured() {
		return errors.New("请先登录 Atlassian Cloud（OAuth 2.0）或在插件配置中填写 API Token")
	}
	fullURL := c.resolveAPIURL(path)
	var bodyBytes []byte
	if reqBody != nil {
		var err error
		bodyBytes, err = json.Marshal(reqBody)
		if err != nil {
			return err
		}
	}

	var prevToken string
	for attempt := 0; attempt < 2; attempt++ {
		authHdr, rawTok, err := c.authHeader(ctx, attempt > 0, prevToken)
		if err != nil {
			return err
		}
		var bodyReader io.Reader
		if bodyBytes != nil {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", authHdr)
		req.Header.Set("Accept", "application/json")
		if bodyBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return err
		}
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxMediaDownloadBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		if resp.StatusCode == http.StatusUnauthorized && c.AuthMode == AuthModeOAuth2 && attempt == 0 {
			prevToken = rawTok
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if resp.StatusCode == http.StatusBadRequest && method == http.MethodPost && strings.HasSuffix(path, "/transitions") {
				return transitionValidationError(respBytes)
			}
			msg := truncateRunes(strings.TrimSpace(string(respBytes)), 400)
			return fmt.Errorf("Atlassian API %s %s 返回 %d: %s", method, path, resp.StatusCode, msg)
		}
		if out != nil && len(respBytes) > 0 {
			if err := json.Unmarshal(respBytes, out); err != nil {
				return fmt.Errorf("解析 Atlassian API 响应失败: %w", err)
			}
			if paged, ok := out.(interface{ readPagination(http.Header) }); ok {
				paged.readPagination(resp.Header)
			}
		}
		return nil
	}
	return errors.New("Atlassian API 鉴权失败，请重新登录")
}

// resolveMediaTarget normalizes relative or site-hosted Confluence/Jira attachment URLs
// into the proper authenticated endpoint while rejecting cross-host SSRF URLs.
func (c *CloudClient) resolveMediaTarget(rawURL string) (string, error) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return "", fmt.Errorf("媒体地址为空")
	}
	if c.AuthMode == AuthModeOAuth2 {
		if strings.HasPrefix(target, "/") {
			if strings.HasPrefix(target, "/rest/api/") || strings.HasPrefix(target, "/secure/") {
				return c.apiBase() + "/ex/jira/" + c.CloudID + target, nil
			}
			if !strings.HasPrefix(target, "/wiki/") {
				target = "/wiki" + target
			}
			return c.apiBase() + "/ex/confluence/" + c.CloudID + target, nil
		}
		parsed, err := url.Parse(target)
		if err != nil {
			return "", fmt.Errorf("无效媒体地址: %q", rawURL)
		}
		if c.isAllowedAuthHost(parsed) {
			return target, nil
		}
		// Rewrite same-site Atlassian Cloud attachment links (e.g. https://org.atlassian.net/wiki/download/...)
		// onto the OAuth 2.0 api.atlassian.com/ex/... gateway so Bearer tokens work securely.
		if c.isSiteHost(parsed) {
			p := parsed.RequestURI()
			if strings.HasPrefix(p, "/rest/api/") || strings.HasPrefix(p, "/secure/") {
				return c.apiBase() + "/ex/jira/" + c.CloudID + p, nil
			}
			if !strings.HasPrefix(p, "/wiki/") {
				p = "/wiki" + p
			}
			return c.apiBase() + "/ex/confluence/" + c.CloudID + p, nil
		}
		return "", fmt.Errorf("安全策略已拦截非 Atlassian 同源媒体地址: %q", rawURL)
	}

	if strings.HasPrefix(target, "/") {
		target = c.SiteURL + target
	}
	parsed, err := url.Parse(target)
	if err != nil || !c.isAllowedAuthHost(parsed) {
		return "", fmt.Errorf("安全策略已拦截非 Atlassian 同源媒体地址: %q", rawURL)
	}
	return target, nil
}

// DownloadMedia fetches authenticated media bytes strictly from the configured
// Atlassian Cloud host (refusing cross-host / SSRF targets to protect credentials).
func (c *CloudClient) DownloadMedia(ctx context.Context, rawURL string) (data []byte, mimeType string, err error) {
	if !c.Configured() {
		return nil, "", errors.New("Atlassian Cloud 未配置")
	}
	target, err := c.resolveMediaTarget(rawURL)
	if err != nil {
		return nil, "", err
	}

	var prevToken string
	for attempt := 0; attempt < 2; attempt++ {
		authHdr, rawTok, err := c.authHeader(ctx, attempt > 0, prevToken)
		if err != nil {
			return nil, "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("Authorization", authHdr)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode == http.StatusUnauthorized && c.AuthMode == AuthModeOAuth2 && attempt == 0 {
			_ = resp.Body.Close()
			prevToken = rawTok
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return nil, "", fmt.Errorf("下载附件失败 (%d)", resp.StatusCode)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxMediaDownloadBytes+1))
		mimeType = resp.Header.Get("Content-Type")
		_ = resp.Body.Close()
		if err != nil {
			return nil, "", err
		}
		if len(data) > maxMediaDownloadBytes {
			return nil, "", fmt.Errorf("附件体积超过 10MB 限制")
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		return data, mimeType, nil
	}
	return nil, "", errors.New("下载附件鉴权失败")
}

// --- Jira Cloud REST API v3 types & methods ---

type JiraUser struct {
	AccountID    string `json:"accountId"`
	DisplayName  string `json:"displayName"`
	EmailAddress string `json:"emailAddress"`
}

type JiraIssueType struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Subtask        bool   `json:"subtask"`
	HierarchyLevel int    `json:"hierarchyLevel"`
}

type JiraIssueStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	StatusCategory struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	} `json:"statusCategory"`
}

type JiraIssuePriority struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type JiraSubtask struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Fields struct {
		Summary   string             `json:"summary"`
		Status    JiraIssueStatus    `json:"status"`
		Priority  *JiraIssuePriority `json:"priority"`
		IssueType JiraIssueType      `json:"issuetype"`
	} `json:"fields"`
}

func (st JiraSubtask) toIssue() JiraIssue {
	var iss JiraIssue
	iss.ID = st.ID
	iss.Key = st.Key
	iss.Fields.Summary = st.Fields.Summary
	iss.Fields.Status = st.Fields.Status
	iss.Fields.Priority = st.Fields.Priority
	iss.Fields.IssueType = st.Fields.IssueType
	return iss
}

func isEpicIssueType(t JiraIssueType) bool {
	if t.HierarchyLevel > 0 {
		return true
	}
	name := strings.TrimSpace(t.Name)
	return strings.EqualFold(name, "epic") || strings.Contains(name, "史诗") || strings.Contains(name, "史詩")
}

// isStoryIssueType verifies whether a Jira issue type is a Story (matching the
// branch-naming rule: never guess Story from display-only heuristics on subtasks or Epics).
func isStoryIssueType(t JiraIssueType) bool {
	if t.Subtask || isEpicIssueType(t) {
		return false
	}
	name := strings.TrimSpace(t.Name)
	lower := strings.ToLower(name)
	return strings.EqualFold(name, "story") ||
		strings.Contains(lower, "story") ||
		strings.Contains(name, "故事")
}

func isJiraStatusDone(st JiraIssueStatus) bool {
	if cat := strings.TrimSpace(st.StatusCategory.Key); cat != "" {
		return strings.EqualFold(cat, "done")
	}
	name := strings.ToLower(strings.TrimSpace(st.Name))
	return name == "done" || name == "closed" || name == "resolved" || name == "已完成" || name == "已关闭" || name == "完成"
}

type JiraSearchPage struct {
	Issues        []JiraIssue `json:"issues"`
	NextPageToken string      `json:"nextPageToken"`
	IsLast        *bool       `json:"isLast"`
}

type JiraIssue struct {
	StartDate string `json:"-"`
	Sprint    string `json:"-"`
	ID        string `json:"id"`
	Key       string `json:"key"`
	Fields    struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Parent      *struct {
			Key    string `json:"key"`
			Fields struct {
				Summary   string          `json:"summary"`
				Status    JiraIssueStatus `json:"status"`
				IssueType JiraIssueType   `json:"issuetype"`
			} `json:"fields"`
		} `json:"parent"`
		Subtasks  []JiraSubtask      `json:"subtasks"`
		Status    JiraIssueStatus    `json:"status"`
		Priority  *JiraIssuePriority `json:"priority"`
		IssueType JiraIssueType      `json:"issuetype"`
		Assignee  *JiraUser          `json:"assignee"`
		Reporter  *JiraUser          `json:"reporter"`
		Labels    []string           `json:"labels"`
		Updated   string             `json:"updated"`
		DueDate   string             `json:"duedate"`
		Comment   *struct {
			Comments []JiraComment `json:"comments"`
		} `json:"comment"`
		Attachment           []JiraAttachment `json:"attachment"`
		TimeTracking         JiraTimeTracking `json:"timetracking"`
		TimeOriginalEstimate *int64           `json:"timeoriginalestimate"`
		TimeEstimate         *int64           `json:"timeestimate"`
		TimeSpent            *int64           `json:"timespent"`
	} `json:"fields"`
}

type JiraComment struct {
	ID      string          `json:"id"`
	Author  JiraUser        `json:"author"`
	Created string          `json:"created"`
	Body    json.RawMessage `json:"body"`
}

type JiraAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	Content  string `json:"content"`
}

type JiraRemoteLink struct {
	ID     int `json:"id"`
	Object struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	} `json:"object"`
}

type JiraTransition struct {
	ID     string                         `json:"id"`
	Name   string                         `json:"name"`
	Fields map[string]jiraTransitionField `json:"fields"`
	To     struct {
		Name           string               `json:"name"`
		StatusCategory struct{ Key string } `json:"statusCategory"`
	} `json:"to"`
}

func (c *CloudClient) Myself(ctx context.Context) (JiraUser, error) {
	var u JiraUser
	err := c.doJSON(ctx, http.MethodGet, "/rest/api/3/myself", nil, &u)
	return u, err
}

func (c *CloudClient) SearchJira(ctx context.Context, jql string, maxResults int) ([]JiraIssue, error) {
	if maxResults <= 0 || maxResults > 50 {
		maxResults = 30
	}
	payload := map[string]any{
		"jql":        jql,
		"maxResults": maxResults,
		"fields":     []string{"summary", "status", "priority", "issuetype", "assignee", "updated", "labels"},
	}
	var out struct {
		Issues []JiraIssue `json:"issues"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/rest/api/3/search/jql", payload, &out)
	return out.Issues, err
}

func (c *CloudClient) SearchJiraChildren(ctx context.Context, parentKey, cursor string, maxResults int) (JiraSearchPage, error) {
	key := strings.ToUpper(strings.TrimSpace(parentKey))
	if !jiraKeyExactRe.MatchString(key) {
		return JiraSearchPage{}, fmt.Errorf("无效的父工单号 %q", parentKey)
	}
	if maxResults <= 0 || maxResults > 50 {
		maxResults = 30
	}
	payload := map[string]any{
		"jql":        fmt.Sprintf("parent = %s ORDER BY created ASC, key ASC", key),
		"maxResults": maxResults,
		"fields":     []string{"summary", "status", "priority", "issuetype", "assignee", "updated", "duedate", "timeestimate", "timetracking", "subtasks"},
	}
	if strings.TrimSpace(cursor) != "" {
		payload["nextPageToken"] = strings.TrimSpace(cursor)
	}
	var page JiraSearchPage
	if err := c.doJSON(ctx, http.MethodPost, "/rest/api/3/search/jql", payload, &page); err != nil {
		return page, err
	}
	filtered := page.Issues[:0]
	for _, iss := range page.Issues {
		k := strings.ToUpper(strings.TrimSpace(iss.Key))
		if !jiraKeyExactRe.MatchString(k) || strings.EqualFold(k, key) {
			continue
		}
		iss.Key = k
		filtered = append(filtered, iss)
	}
	page.Issues = filtered
	return page, nil
}

func mergeJiraChildren(enriched []JiraIssue, fallback []JiraSubtask, parentKey string) []JiraIssue {
	seen := make(map[string]struct{}, len(enriched)+len(fallback))
	out := make([]JiraIssue, 0, len(enriched)+len(fallback))
	appendIssue := func(iss JiraIssue) {
		k := strings.ToUpper(strings.TrimSpace(iss.Key))
		if !jiraKeyExactRe.MatchString(k) || strings.EqualFold(k, parentKey) {
			return
		}
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		iss.Key = k
		out = append(out, iss)
	}
	for _, iss := range enriched {
		appendIssue(iss)
	}
	for _, st := range fallback {
		appendIssue(st.toIssue())
	}
	return out
}

func (c *CloudClient) GetJiraIssue(ctx context.Context, key string) (JiraIssue, error) {
	return c.jiraDetails(ctx, key, "10015")
}

func (c *CloudClient) jiraDetails(ctx context.Context, key, start string) (JiraIssue, error) {
	startField := "customfield_" + start
	fields := "summary,description,parent,subtasks,status,priority,assignee,reporter,issuetype,labels,comment,attachment,updated,duedate,customfield_10020," + startField + "," + jiraTimeFields
	var issue JiraIssue
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/rest/api/3/issue/"+url.PathEscape(key)+"?fields="+fields, nil, &raw); err != nil {
		return issue, err
	}
	if err := json.Unmarshal(raw, &issue); err != nil {
		return issue, err
	}
	// Start date IDs vary by site. A site without Jira Software may have
	// an unrelated field at 10020, so only read actual sprint objects.
	var extra struct{ Fields map[string]json.RawMessage }
	if err := json.Unmarshal(raw, &extra); err != nil {
		return issue, err
	}
	_ = json.Unmarshal(extra.Fields[startField], &issue.StartDate)
	var sprints []struct{ Name, State string }
	if json.Unmarshal(extra.Fields["customfield_10020"], &sprints) == nil {
		for _, s := range sprints {
			if strings.EqualFold(s.State, "active") {
				issue.Sprint = s.Name
				break
			}
		}
	}
	return issue, nil
}

func (c *CloudClient) GetJiraRemoteLinks(ctx context.Context, key string) ([]JiraRemoteLink, error) {
	var links []JiraRemoteLink
	err := c.doJSON(ctx, http.MethodGet, "/rest/api/3/issue/"+url.PathEscape(key)+"/remotelink", nil, &links)
	return links, err
}

func (c *CloudClient) GetJiraTransitions(ctx context.Context, key string) ([]JiraTransition, error) {
	var out struct {
		Transitions []JiraTransition `json:"transitions"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/rest/api/3/issue/"+url.PathEscape(key)+"/transitions?expand=transitions.fields", nil, &out)
	return out.Transitions, err
}

func (c *CloudClient) transitionJiraIssue(ctx context.Context, key, transitionID string, fields map[string]any) error {
	payload := map[string]any{
		"transition": map[string]string{"id": transitionID},
	}
	if len(fields) > 0 {
		payload["fields"] = fields
	}
	err := c.doJSON(ctx, http.MethodPost, "/rest/api/3/issue/"+url.PathEscape(key)+"/transitions", payload, nil)
	if err == nil {
		c.documents.clear()
	}
	return err
}

func (c *CloudClient) GetProjectIssueTypes(ctx context.Context, projectKey string) ([]JiraIssueType, error) {
	proj := strings.ToUpper(strings.TrimSpace(projectKey))
	if proj == "" {
		return nil, fmt.Errorf("项目标识为空")
	}
	var out struct {
		IssueTypes []JiraIssueType `json:"issueTypes"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/rest/api/3/project/"+url.PathEscape(proj), nil, &out); err != nil {
		return nil, err
	}
	return out.IssueTypes, nil
}

func (c *CloudClient) CreateJiraChildIssue(ctx context.Context, parentKey string, parentIsEpic bool, summary, description, assigneeAccountID string) (string, error) {
	pKey := strings.ToUpper(strings.TrimSpace(parentKey))
	if !jiraKeyExactRe.MatchString(pKey) {
		return "", fmt.Errorf("无效的父工单号 %q", parentKey)
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return "", fmt.Errorf("请输入子任务标题")
	}
	projectKey, _, ok := strings.Cut(pKey, "-")
	if !ok || projectKey == "" {
		return "", fmt.Errorf("无法从 %q 解析项目标识", pKey)
	}

	issueTypeField := map[string]any{"name": "Sub-task"}
	if parentIsEpic {
		issueTypeField = map[string]any{"name": "Task"}
	}
	if types, err := c.GetProjectIssueTypes(ctx, projectKey); err == nil && len(types) > 0 {
		if !parentIsEpic {
			for _, it := range types {
				if it.Subtask && it.ID != "" {
					issueTypeField = map[string]any{"id": it.ID}
					break
				}
			}
		} else {
			for _, it := range types {
				if !it.Subtask && !isEpicIssueType(it) && it.ID != "" {
					if strings.EqualFold(it.Name, "Task") || strings.EqualFold(it.Name, "Story") || strings.Contains(it.Name, "任务") || strings.Contains(it.Name, "故事") {
						issueTypeField = map[string]any{"id": it.ID}
						break
					}
					issueTypeField = map[string]any{"id": it.ID}
				}
			}
		}
	}

	fields := map[string]any{
		"project":   map[string]string{"key": projectKey},
		"parent":    map[string]string{"key": pKey},
		"issuetype": issueTypeField,
		"summary":   summary,
	}
	if desc := strings.TrimSpace(description); desc != "" {
		fields["description"] = MarkdownToSimpleADF(desc)
	}
	if acc := strings.TrimSpace(assigneeAccountID); acc != "" {
		fields["assignee"] = map[string]string{"accountId": acc}
	}
	var created struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/rest/api/3/issue", map[string]any{"fields": fields}, &created); err != nil {
		return "", err
	}
	c.documents.clear()
	return strings.ToUpper(strings.TrimSpace(created.Key)), nil
}

func (c *CloudClient) AddJiraComment(ctx context.Context, key, markdown string) error {
	payload := map[string]any{
		"body": MarkdownToSimpleADF(markdown),
	}
	err := c.doJSON(ctx, http.MethodPost, "/rest/api/3/issue/"+url.PathEscape(key)+"/comment", payload, nil)
	if err == nil {
		c.documents.clear()
	}
	return err
}

// --- Confluence Cloud REST API v2 + v1 CQL Search ---

type ConfluenceSpace struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type ConfluencePage struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	SpaceID string `json:"spaceId"`
	Status  string `json:"status"`
	Version *struct {
		Number    int    `json:"number"`
		CreatedAt string `json:"createdAt"`
	} `json:"version"`
	Links struct {
		WebUI string `json:"webui"`
	} `json:"_links"`
	Body *struct {
		AtlasDocFormat *struct {
			Value json.RawMessage `json:"value"`
		} `json:"atlas_doc_format"`
		Storage *struct {
			Value string `json:"value"`
		} `json:"storage"`
	} `json:"body"`
}

type ConfluenceAttachment struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	FileID       string `json:"fileId"`
	MediaType    string `json:"mediaType"`
	DownloadLink string `json:"downloadLink"`
}

func (c *CloudClient) ListConfluenceSpaces(ctx context.Context, limit int) ([]ConfluenceSpace, error) {
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	var out struct {
		Results []ConfluenceSpace `json:"results"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/wiki/api/v2/spaces?status=current&limit="+strconv.Itoa(limit), nil, &out)
	return out.Results, err
}

func (c *CloudClient) ListSpaceRootPages(ctx context.Context, spaceID string, limit int) ([]ConfluencePage, error) {
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	var out struct {
		Results []ConfluencePage `json:"results"`
	}
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/wiki/api/v2/spaces/%s/pages?depth=root&status=current&limit=%d", url.PathEscape(spaceID), limit), nil, &out)
	return out.Results, err
}

func (c *CloudClient) ListPageChildren(ctx context.Context, pageID string, limit int) ([]ConfluencePage, error) {
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	var out struct {
		Results []ConfluencePage `json:"results"`
	}
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/wiki/api/v2/pages/%s/children?limit=%d", url.PathEscape(pageID), limit), nil, &out)
	return out.Results, err
}

func (c *CloudClient) GetConfluencePage(ctx context.Context, pageID string) (ConfluencePage, error) {
	var page ConfluencePage
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/wiki/api/v2/pages/%s?body-format=atlas_doc_format", url.PathEscape(pageID)), nil, &page)
	if err == nil && page.Body != nil && page.Body.AtlasDocFormat != nil && hasNonEmptyADF(page.Body.AtlasDocFormat.Value) {
		return page, nil
	}
	// Fallback to storage XHTML for legacy Confluence pages.
	var storagePage ConfluencePage
	if err2 := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/wiki/api/v2/pages/%s?body-format=storage", url.PathEscape(pageID)), nil, &storagePage); err2 == nil {
		return storagePage, nil
	}
	return page, err
}

func hasNonEmptyADF(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == `""` || s == "{}" {
		return false
	}
	if strings.HasPrefix(s, `"`) {
		var inner string
		if json.Unmarshal(raw, &inner) == nil {
			inner = strings.TrimSpace(inner)
			return inner != "" && inner != "null" && inner != "{}"
		}
	}
	return true
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func (c *CloudClient) ListConfluenceAttachments(ctx context.Context, pageID string) ([]ConfluenceAttachment, error) {
	var out struct {
		Results []ConfluenceAttachment `json:"results"`
	}
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/wiki/api/v2/pages/%s/attachments?limit=50", url.PathEscape(pageID)), nil, &out)
	return out.Results, err
}

// SearchConfluence executes a CQL query via Confluence v1 search endpoint (full-text search).
func (c *CloudClient) SearchConfluence(ctx context.Context, query, spaceKey string, limit int) ([]ConfluencePage, error) {
	if limit <= 0 || limit > 30 {
		limit = 20
	}
	var clauses []string
	clauses = append(clauses, `type = "page"`)
	if strings.TrimSpace(spaceKey) != "" {
		if keys := configuredSpaces(spaceKey); len(keys) == 1 {
			clauses = append(clauses, "space = "+quoteQuery(keys[0]))
		} else if len(keys) > 1 {
			clauses = append(clauses, "space in "+quotedList(keys))
		}
	}
	if q := strings.TrimSpace(query); q != "" {
		clauses = append(clauses, fmt.Sprintf(`text ~ %q`, q))
	}
	cql := strings.Join(clauses, " AND ") + " ORDER BY lastmodified DESC"
	endpoint := "/wiki/rest/api/search?cql=" + url.QueryEscape(cql) + "&limit=" + strconv.Itoa(limit)
	var out struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"content"`
		} `json:"results"`
	}
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &out); err != nil {
		return nil, err
	}
	pages := make([]ConfluencePage, 0, len(out.Results))
	for _, r := range out.Results {
		id := r.Content.ID
		title := r.Content.Title
		if title == "" {
			title = r.Title
		}
		if id == "" {
			continue
		}
		p := ConfluencePage{ID: id, Title: title}
		p.Links.WebUI = r.URL
		pages = append(pages, p)
	}
	return pages, nil
}
