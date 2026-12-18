package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (p *SlackPlugin) ListMCPTools(context.Context) ([]godeplugin.MCPToolDef, error) {
	return []godeplugin.MCPToolDef{
		{
			Name:        "slack_list_channels",
			Description: "List Slack channels or direct messages visible to the authenticated user.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"types":{"type":"string","description":"Comma-separated channel types: public_channel,private_channel,im,mpim"},"cursor":{"type":"string"},"limit":{"type":"integer","description":"Max channels to return (default 30)"}}}`),
		},
		{
			Name:        "slack_get_channel_history",
			Description: "Fetch recent messages in a Slack channel by channel ID.",
			InputSchema: json.RawMessage(`{"type":"object","required":["channel_id"],"properties":{"channel_id":{"type":"string","description":"Slack channel ID, e.g. C0BHJGF2S"},"cursor":{"type":"string"},"limit":{"type":"integer","description":"Max messages to return (default 20)"}}}`),
		},
		{
			Name:        "slack_get_thread",
			Description: "Fetch all replies in a Slack thread given channel_id and thread_ts.",
			InputSchema: json.RawMessage(`{"type":"object","required":["channel_id","thread_ts"],"properties":{"channel_id":{"type":"string"},"thread_ts":{"type":"string","description":"Parent message timestamp"},"limit":{"type":"integer"}}}`),
		},
		{
			Name:        "slack_search_messages",
			Description: "Search Slack messages across public and private channels.",
			InputSchema: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","description":"Search keywords or Slack search operators"},"limit":{"type":"integer","description":"Max hits (default 15)"}}}`),
		},
		{
			Name:        "slack_post_message",
			Description: "Send a message to a Slack channel or reply to an existing thread.",
			Risk:        "write",
			InputSchema: json.RawMessage(`{"type":"object","required":["channel_id","text"],"properties":{"channel_id":{"type":"string"},"thread_ts":{"type":"string","description":"Optional parent thread timestamp to reply to"},"text":{"type":"string","description":"Message text"}}}`),
		},
		{
			Name:        "slack_add_reaction",
			Description: "Add an emoji reaction to a Slack message.",
			Risk:        "write",
			InputSchema: json.RawMessage(`{"type":"object","required":["channel_id","timestamp","emoji"],"properties":{"channel_id":{"type":"string"},"timestamp":{"type":"string"},"emoji":{"type":"string","description":"Emoji name without colons, e.g. thumbsup"}}}`),
		},
	}, nil
}

func (p *SlackPlugin) CallMCPTool(ctx context.Context, params godeplugin.MCPToolCallParams) (godeplugin.MCPToolCallResult, error) {
	b := p.getBackend()
	if b == nil || !b.Configured() {
		return mcpErr("Slack 插件尚未配置"), nil
	}

	switch params.Name {
	case "slack_list_channels":
		var in struct {
			Types  string `json:"types"`
			Cursor string `json:"cursor"`
			Limit  int    `json:"limit"`
		}
		_ = json.Unmarshal(params.Arguments, &in)
		if strings.TrimSpace(in.Types) == "" {
			in.Types = "public_channel,private_channel"
		}
		page, err := p.cachedListChannels(ctx, in.Types, in.Cursor, in.Limit, false)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(page), nil

	case "slack_get_channel_history":
		var in struct {
			ChannelID string `json:"channel_id"`
			Cursor    string `json:"cursor"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.ChannelID) == "" {
			return mcpErr("channel_id is required"), nil
		}
		page, err := p.cachedReadChannel(ctx, in.ChannelID, in.Cursor, in.Limit, false)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(page), nil

	case "slack_get_thread":
		var in struct {
			ChannelID string `json:"channel_id"`
			ThreadTS  string `json:"thread_ts"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.ChannelID) == "" || strings.TrimSpace(in.ThreadTS) == "" {
			return mcpErr("channel_id and thread_ts are required"), nil
		}
		page, err := p.cachedReadThread(ctx, in.ChannelID, in.ThreadTS, "", in.Limit, false)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(page), nil

	case "slack_search_messages":
		var in struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.Query) == "" {
			return mcpErr("query is required"), nil
		}
		page, err := p.cachedSearch(ctx, in.Query, in.Limit, false)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(page), nil

	case "slack_post_message":
		var in struct {
			ChannelID string `json:"channel_id"`
			ThreadTS  string `json:"thread_ts"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.ChannelID) == "" || strings.TrimSpace(in.Text) == "" {
			return mcpErr("channel_id and text are required"), nil
		}
		msg, err := b.SendMessage(ctx, in.ChannelID, in.ThreadTS, in.Text)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		p.cache.InvalidateChannel(in.ChannelID)
		if strings.TrimSpace(in.ThreadTS) != "" {
			p.cache.InvalidateThread(in.ChannelID, in.ThreadTS)
		}
		p.invalidateWorkspaceSessions()
		return mcpJSON(msg), nil

	case "slack_add_reaction":
		var in struct {
			ChannelID string `json:"channel_id"`
			Timestamp string `json:"timestamp"`
			Emoji     string `json:"emoji"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.ChannelID) == "" || strings.TrimSpace(in.Timestamp) == "" || strings.TrimSpace(in.Emoji) == "" {
			return mcpErr("channel_id, timestamp, and emoji are required"), nil
		}
		if err := b.AddReaction(ctx, in.ChannelID, in.Timestamp, in.Emoji); err != nil {
			return mcpErr(err.Error()), nil
		}
		p.cache.InvalidateChannel(in.ChannelID)
		return mcpJSON(map[string]any{"ok": true}), nil
	}

	return mcpErr("unknown MCP tool: " + params.Name), nil
}

func mcpJSON(v any) godeplugin.MCPToolCallResult {
	raw, _ := json.MarshalIndent(v, "", "  ")
	return godeplugin.MCPToolCallResult{
		Content: []godeplugin.MCPContentBlock{{Type: "text", Text: string(raw)}},
	}
}

func mcpErr(msg string) godeplugin.MCPToolCallResult {
	return godeplugin.MCPToolCallResult{
		IsError: true,
		Content: []godeplugin.MCPContentBlock{{Type: "text", Text: msg}},
	}
}
