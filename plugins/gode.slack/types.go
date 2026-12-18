package main

import (
	"context"
	"time"
)

const (
	pluginID            = "gode.slack"
	slackSidebarViewID  = "slack.explorer"
	slackWorkspacePanel = "slack_workspace"

	BackendModeClaudeRelay = "claude_relay"
	BackendModeToken       = "token"
)

// AccountInfo describes the authenticated Slack connection.
type AccountInfo struct {
	Workspace string `json:"workspace,omitempty"`
	TeamID    string `json:"teamId,omitempty"`
	User      string `json:"user,omitempty"`
	UserID    string `json:"userId,omitempty"`
	Mode      string `json:"mode"`
	Detail    string `json:"detail,omitempty"`
}

// Channel represents a Slack channel, private group, DM, or group DM.
type Channel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // "public", "private", "im", "mpim"
	Topic      string `json:"topic,omitempty"`
	Purpose    string `json:"purpose,omitempty"`
	IsArchived bool   `json:"isArchived,omitempty"`
	NumMembers int    `json:"numMembers,omitempty"`
	Pinned     bool   `json:"pinned,omitempty"`
	LastTS     string `json:"lastTs,omitempty"`
}

// ChannelPage is a paginated list of Slack channels.
type ChannelPage struct {
	Channels   []Channel `json:"channels"`
	NextCursor string    `json:"nextCursor,omitempty"`
	HasMore    bool      `json:"hasMore,omitempty"`
	SelfName   string    `json:"-"`
}

// Reaction is one emoji reaction pill on a Slack message.
type Reaction struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	Mine  bool   `json:"mine,omitempty"`
}

// Message represents a Slack channel or thread message.
type Message struct {
	TS          string     `json:"ts"`
	ThreadTS    string     `json:"threadTs,omitempty"`
	ChannelID   string     `json:"channelId,omitempty"`
	ChannelName string     `json:"channelName,omitempty"`
	Author      string     `json:"author"`
	AuthorEmail string     `json:"authorEmail,omitempty"`
	AuthorID    string     `json:"authorId,omitempty"`
	TimeText    string     `json:"timeText,omitempty"`
	Text        string     `json:"text"`
	ReplyCount  int        `json:"replyCount,omitempty"`
	Reactions   []Reaction `json:"reactions,omitempty"`
	Permalink   string     `json:"permalink,omitempty"`
}

// MessagePage is a paginated list of Slack messages.
type MessagePage struct {
	ChannelID   string    `json:"channelId,omitempty"`
	ChannelName string    `json:"channelName,omitempty"`
	Messages    []Message `json:"messages"`
	NextCursor  string    `json:"nextCursor,omitempty"`
	HasMore     bool      `json:"hasMore,omitempty"`
}

// SearchHit is one search match returned across channels.
type SearchHit struct {
	ChannelID    string   `json:"channelId"`
	ChannelName  string   `json:"channelName"`
	ChannelKind  string   `json:"channelKind,omitempty"`
	Participants []string `json:"participants,omitempty"`
	TS           string   `json:"ts"`
	ThreadTS     string   `json:"threadTs,omitempty"`
	Author       string   `json:"author"`
	AuthorID     string   `json:"authorId,omitempty"`
	TimeText     string   `json:"timeText,omitempty"`
	Text         string   `json:"text"`
	ReplyCount   int      `json:"replyCount,omitempty"`
	Permalink    string   `json:"permalink,omitempty"`
}

// SearchPage is a search response across Slack messages.
type SearchPage struct {
	Query   string      `json:"query"`
	Hits    []SearchHit `json:"hits"`
	HasMore bool        `json:"hasMore,omitempty"`
}

// RelayStats tracks diagnostic stats for backend calls.
type RelayStats struct {
	Requests    int           `json:"requests"`
	LastLatency time.Duration `json:"lastLatency"`
	LastCostUSD float64       `json:"lastCostUsd,omitempty"`
}

// Backend abstracts how Slack data is read/written (Claude Relay or native Slack API).
type Backend interface {
	Mode() string
	Configured() bool
	StatusLabel() string
	TestConnection(ctx context.Context) (AccountInfo, error)
	ListChannels(ctx context.Context, types string, cursor string, limit int) (ChannelPage, error)
	ReadChannel(ctx context.Context, channelID string, cursor string, limit int) (MessagePage, error)
	ReadThread(ctx context.Context, channelID string, threadTS string, cursor string, limit int) (MessagePage, error)
	SearchMessages(ctx context.Context, query string, limit int) (SearchPage, error)
	SendMessage(ctx context.Context, channelID string, threadTS string, text string) (Message, error)
	AddReaction(ctx context.Context, channelID string, timestamp string, emoji string) error
	Stats() RelayStats
	Close() error
}
