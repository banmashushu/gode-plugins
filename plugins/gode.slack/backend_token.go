package main

import (
	"bytes"
	"context"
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

const defaultSlackAPIBase = "https://slack.com/api"

// SlackTokenBackend calls the official Slack Web API directly using a User Token
// (xoxp-) or Bot Token (xoxb-).
type SlackTokenBackend struct {
	apiBase    string
	token      string
	httpClient *http.Client

	mu    sync.RWMutex
	users map[string]string
	stats RelayStats
}

func NewSlackTokenBackend(token, apiBase string) *SlackTokenBackend {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = defaultSlackAPIBase
	}
	return &SlackTokenBackend{
		apiBase: base,
		token:   strings.TrimSpace(token),
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
		},
		users: map[string]string{},
	}
}

func (b *SlackTokenBackend) Mode() string { return BackendModeToken }

func (b *SlackTokenBackend) Configured() bool { return b.token != "" }

func (b *SlackTokenBackend) StatusLabel() string {
	if strings.HasPrefix(b.token, "xoxb-") {
		return "Slack Bot Token"
	}
	return "Slack User Token"
}

func (b *SlackTokenBackend) Stats() RelayStats {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.stats
}

func (b *SlackTokenBackend) Close() error { return nil }

func (b *SlackTokenBackend) apiGet(ctx context.Context, method string, q url.Values, out any) error {
	if !b.Configured() {
		return errors.New("未配置 Slack Token")
	}
	t0 := time.Now()
	endpoint := b.apiBase + "/" + method
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Accept", "application/json")
	return b.doJSON(req, t0, out)
}

func (b *SlackTokenBackend) apiPost(ctx context.Context, method string, payload any, out any) error {
	if !b.Configured() {
		return errors.New("未配置 Slack Token")
	}
	t0 := time.Now()
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.apiBase+"/"+method, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	return b.doJSON(req, t0, out)
}

func (b *SlackTokenBackend) doJSON(req *http.Request, started time.Time, out any) error {
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.stats.Requests++
	b.stats.LastLatency = time.Since(started)
	b.mu.Unlock()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Slack API HTTP %d: %s", resp.StatusCode, truncateRunes(string(body), 200))
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("decode Slack response: %w", err)
	}
	if !env.OK {
		return fmt.Errorf("Slack API 错误: %s", env.Error)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode Slack payload: %w", err)
		}
	}
	return nil
}

func (b *SlackTokenBackend) resolveUserName(ctx context.Context, userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "Slack"
	}
	b.mu.RLock()
	if name, ok := b.users[userID]; ok {
		b.mu.RUnlock()
		return name
	}
	b.mu.RUnlock()

	q := url.Values{"user": {userID}}
	var resp struct {
		User struct {
			RealName string `json:"real_name"`
			Name     string `json:"name"`
			Profile  struct {
				DisplayName string `json:"display_name"`
				RealName    string `json:"real_name"`
			} `json:"profile"`
		} `json:"user"`
	}
	if err := b.apiGet(ctx, "users.info", q, &resp); err == nil {
		name := strings.TrimSpace(resp.User.Profile.DisplayName)
		if name == "" {
			name = strings.TrimSpace(resp.User.Profile.RealName)
		}
		if name == "" {
			name = strings.TrimSpace(resp.User.RealName)
		}
		if name == "" {
			name = strings.TrimSpace(resp.User.Name)
		}
		if name != "" {
			b.mu.Lock()
			b.users[userID] = name
			b.mu.Unlock()
			return name
		}
	}
	return userID
}

func (b *SlackTokenBackend) TestConnection(ctx context.Context) (AccountInfo, error) {
	var resp struct {
		Team   string `json:"team"`
		TeamID string `json:"team_id"`
		User   string `json:"user"`
		UserID string `json:"user_id"`
	}
	if err := b.apiGet(ctx, "auth.test", nil, &resp); err != nil {
		return AccountInfo{}, err
	}
	return AccountInfo{
		Workspace: resp.Team,
		TeamID:    resp.TeamID,
		User:      resp.User,
		UserID:    resp.UserID,
		Mode:      BackendModeToken,
		Detail:    fmt.Sprintf("已连接 %s (@%s)", resp.Team, resp.User),
	}, nil
}

func (b *SlackTokenBackend) ListChannels(ctx context.Context, types string, cursor string, limit int) (ChannelPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if strings.TrimSpace(types) == "" {
		types = "public_channel,private_channel"
	}
	q := url.Values{
		"types":            {types},
		"limit":            {strconv.Itoa(limit)},
		"exclude_archived": {"true"},
	}
	if strings.TrimSpace(cursor) != "" {
		q.Set("cursor", strings.TrimSpace(cursor))
	}
	var resp struct {
		Channels []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			User       string `json:"user"`
			IsPrivate  bool   `json:"is_private"`
			IsIM       bool   `json:"is_im"`
			IsMPIM     bool   `json:"is_mpim"`
			IsArchived bool   `json:"is_archived"`
			NumMembers int    `json:"num_members"`
			Topic      struct {
				Value string `json:"value"`
			} `json:"topic"`
			Purpose struct {
				Value string `json:"value"`
			} `json:"purpose"`
		} `json:"channels"`
		ResponseMetadata struct {
			NextCursor string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := b.apiGet(ctx, "conversations.list", q, &resp); err != nil {
		return ChannelPage{}, err
	}
	page := ChannelPage{
		Channels:   make([]Channel, 0, len(resp.Channels)),
		NextCursor: strings.TrimSpace(resp.ResponseMetadata.NextCursor),
		HasMore:    strings.TrimSpace(resp.ResponseMetadata.NextCursor) != "",
	}
	for _, c := range resp.Channels {
		kind := "public"
		name := c.Name
		switch {
		case c.IsIM:
			kind = "im"
			if name == "" && c.User != "" {
				name = b.resolveUserName(ctx, c.User)
			}
		case c.IsMPIM:
			kind = "mpim"
		case c.IsPrivate:
			kind = "private"
		}
		if name == "" {
			name = c.ID
		}
		page.Channels = append(page.Channels, Channel{
			ID:         c.ID,
			Name:       name,
			Kind:       kind,
			Topic:      strings.TrimSpace(c.Topic.Value),
			Purpose:    strings.TrimSpace(c.Purpose.Value),
			IsArchived: c.IsArchived,
			NumMembers: c.NumMembers,
		})
	}
	return page, nil
}

type slackAPIMsg struct {
	TS         string `json:"ts"`
	ThreadTS   string `json:"thread_ts"`
	User       string `json:"user"`
	Username   string `json:"username"`
	BotID      string `json:"bot_id"`
	Text       string `json:"text"`
	ReplyCount int    `json:"reply_count"`
	Reactions  []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	} `json:"reactions"`
}

func (b *SlackTokenBackend) convertMessages(ctx context.Context, channelID string, raw []slackAPIMsg) []Message {
	out := make([]Message, 0, len(raw))
	for _, m := range raw {
		author := strings.TrimSpace(m.Username)
		if author == "" && m.User != "" {
			author = b.resolveUserName(ctx, m.User)
		}
		if author == "" && m.BotID != "" {
			author = "Bot " + m.BotID
		}
		if author == "" {
			author = "Slack"
		}
		reacts := make([]Reaction, 0, len(m.Reactions))
		for _, r := range m.Reactions {
			reacts = append(reacts, Reaction{Name: r.Name, Count: r.Count})
		}
		out = append(out, Message{
			TS:         m.TS,
			ThreadTS:   m.ThreadTS,
			ChannelID:  channelID,
			Author:     author,
			AuthorID:   m.User,
			TimeText:   formatSlackTS(m.TS),
			Text:       formatSlackMrkdwn(m.Text),
			ReplyCount: m.ReplyCount,
			Reactions:  reacts,
		})
	}
	return out
}

func (b *SlackTokenBackend) ReadChannel(ctx context.Context, channelID string, cursor string, limit int) (MessagePage, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	q := url.Values{
		"channel": {strings.TrimSpace(channelID)},
		"limit":   {strconv.Itoa(limit)},
	}
	if strings.TrimSpace(cursor) != "" {
		q.Set("cursor", strings.TrimSpace(cursor))
	}
	var resp struct {
		Messages         []slackAPIMsg `json:"messages"`
		HasMore          bool          `json:"has_more"`
		ResponseMetadata struct {
			NextCursor string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := b.apiGet(ctx, "conversations.history", q, &resp); err != nil {
		return MessagePage{}, err
	}
	return MessagePage{
		ChannelID:  channelID,
		Messages:   b.convertMessages(ctx, channelID, resp.Messages),
		NextCursor: strings.TrimSpace(resp.ResponseMetadata.NextCursor),
		HasMore:    resp.HasMore || strings.TrimSpace(resp.ResponseMetadata.NextCursor) != "",
	}, nil
}

func (b *SlackTokenBackend) ReadThread(ctx context.Context, channelID string, threadTS string, cursor string, limit int) (MessagePage, error) {
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	q := url.Values{
		"channel": {strings.TrimSpace(channelID)},
		"ts":      {strings.TrimSpace(threadTS)},
		"limit":   {strconv.Itoa(limit)},
	}
	if strings.TrimSpace(cursor) != "" {
		q.Set("cursor", strings.TrimSpace(cursor))
	}
	var resp struct {
		Messages         []slackAPIMsg `json:"messages"`
		HasMore          bool          `json:"has_more"`
		ResponseMetadata struct {
			NextCursor string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := b.apiGet(ctx, "conversations.replies", q, &resp); err != nil {
		return MessagePage{}, err
	}
	return MessagePage{
		ChannelID:  channelID,
		Messages:   b.convertMessages(ctx, channelID, resp.Messages),
		NextCursor: strings.TrimSpace(resp.ResponseMetadata.NextCursor),
		HasMore:    resp.HasMore || strings.TrimSpace(resp.ResponseMetadata.NextCursor) != "",
	}, nil
}

func (b *SlackTokenBackend) SearchMessages(ctx context.Context, query string, limit int) (SearchPage, error) {
	if strings.HasPrefix(b.token, "xoxb-") {
		return SearchPage{}, errors.New("Slack Bot Token (xoxb-) 不支持 search.messages 全文检索，请改用 User Token (xoxp-) 或 Claude 中转模式")
	}
	if limit <= 0 || limit > 30 {
		limit = 15
	}
	q := url.Values{
		"query": {strings.TrimSpace(query)},
		"count": {strconv.Itoa(limit)},
		"sort":  {"timestamp"},
	}
	var resp struct {
		Messages struct {
			Matches []struct {
				TS        string `json:"ts"`
				Username  string `json:"username"`
				User      string `json:"user"`
				Text      string `json:"text"`
				Permalink string `json:"permalink"`
				Channel   struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"channel"`
			} `json:"matches"`
		} `json:"messages"`
	}
	if err := b.apiGet(ctx, "search.messages", q, &resp); err != nil {
		return SearchPage{}, err
	}
	page := SearchPage{
		Query: query,
		Hits:  make([]SearchHit, 0, len(resp.Messages.Matches)),
	}
	for _, m := range resp.Messages.Matches {
		author := strings.TrimSpace(m.Username)
		if author == "" && m.User != "" {
			author = b.resolveUserName(ctx, m.User)
		}
		_, _, threadTS, _ := parseSlackPermalink(m.Permalink)
		page.Hits = append(page.Hits, SearchHit{
			ChannelID:   m.Channel.ID,
			ChannelName: m.Channel.Name,
			TS:          m.TS,
			ThreadTS:    threadTS,
			Author:      author,
			AuthorID:    m.User,
			TimeText:    formatSlackTS(m.TS),
			Text:        formatSlackMrkdwn(m.Text),
			Permalink:   m.Permalink,
		})
	}
	return page, nil
}

func (b *SlackTokenBackend) SendMessage(ctx context.Context, channelID string, threadTS string, text string) (Message, error) {
	payload := map[string]string{
		"channel": strings.TrimSpace(channelID),
		"text":    strings.TrimSpace(text),
	}
	if strings.TrimSpace(threadTS) != "" {
		payload["thread_ts"] = strings.TrimSpace(threadTS)
	}
	var resp struct {
		TS      string `json:"ts"`
		Channel string `json:"channel"`
	}
	if err := b.apiPost(ctx, "chat.postMessage", payload, &resp); err != nil {
		return Message{}, err
	}
	return Message{
		TS:        resp.TS,
		ThreadTS:  strings.TrimSpace(threadTS),
		ChannelID: channelID,
		Author:    "我",
		TimeText:  formatSlackTS(resp.TS),
		Text:      strings.TrimSpace(text),
	}, nil
}

func (b *SlackTokenBackend) AddReaction(ctx context.Context, channelID string, timestamp string, emoji string) error {
	payload := map[string]string{
		"channel":   strings.TrimSpace(channelID),
		"timestamp": strings.TrimSpace(timestamp),
		"name":      strings.Trim(strings.TrimSpace(emoji), ":"),
	}
	return b.apiPost(ctx, "reactions.add", payload, nil)
}
