package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

var slackSidebarTabs = []godeplugin.ViewTab{
	{ID: "channels", Label: "频道"},
	{ID: "dms", Label: "私信"},
	{ID: "search", Label: "搜索"},
}

func (p *SlackPlugin) QueryView(ctx context.Context, params godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	tab := strings.TrimSpace(params.Tab)
	if tab == "" {
		tab = "channels"
	}

	res := godeplugin.ViewQueryResult{
		Tabs:         slackSidebarTabs,
		ActiveTab:    tab,
		CacheSeconds: 120,
	}

	b := p.getBackend()
	if b == nil || !b.Configured() {
		res.StatusText = "未配置"
		res.EmptyState = &godeplugin.EmptyState{
			Title:       "Slack 尚未配置",
			Description: "默认使用本机 Claude Code 的 claude.ai Slack（零审批），或可在插件设置切换为 Slack Token (xoxp-/xoxb-)。",
			ActionID:    "slack.openSettings",
			ActionLabel: "打开插件配置",
		}
		return res, nil
	}

	res.StatusText = b.StatusLabel()
	query := strings.TrimSpace(params.Query)

	// If the user pastes a Slack archive URL in the search box, surface a direct jump item.
	if chID, msgTS, threadTS, ok := parseSlackPermalink(query); ok {
		uri := buildSlackChannelURI(chID)
		label := "打开链接所在频道 " + chID
		if threadTS != "" || msgTS != "" {
			ts := threadTS
			if ts == "" {
				ts = msgTS
			}
			uri = buildSlackThreadURI(chID, ts)
			label = fmt.Sprintf("打开链接所在 Thread (%s)", chID)
		}
		res.Items = []godeplugin.ViewItem{
			{
				ID:          "link:" + chID,
				Title:       label,
				Subtitle:    query,
				Badge:       "直达",
				BadgeTone:   "accent",
				Icon:        "link",
				DocumentURI: uri,
			},
		}
		return res, nil
	}

	switch tab {
	case "dms":
		return p.queryChannelsSidebar(ctx, res, "im,mpim", query, params.Cursor, params.Refresh)
	case "search":
		return p.querySearchSidebar(ctx, res, query, params.Refresh)
	default:
		return p.queryChannelsSidebar(ctx, res, "public_channel,private_channel", query, params.Cursor, params.Refresh)
	}
}

func (p *SlackPlugin) queryChannelsSidebar(ctx context.Context, res godeplugin.ViewQueryResult, types, query, cursor string, refresh bool) (godeplugin.ViewQueryResult, error) {
	if types == "im,mpim" {
		res.SearchPlaceholder = "筛选私信或群聊名称…"
	} else {
		res.SearchPlaceholder = "筛选频道名称，或粘贴 Slack 链接…"
	}

	page, err := p.cachedListChannels(ctx, types, cursor, 30, refresh)
	if err != nil {
		res.Problem = err.Error()
		res.EmptyState = &godeplugin.EmptyState{
			Title:       "无法读取 Slack 频道",
			Description: err.Error(),
			ActionID:    "slack.openWorkspace",
			ActionLabel: "打开 Slack 工作台",
		}
		return res, nil
	}

	items := make([]godeplugin.ViewItem, 0, len(page.Channels)+1)
	if cursor == "" {
		items = append(items, godeplugin.ViewItem{
			ID:        "action:open_workspace",
			Title:     "打开 Slack 工作台",
			Subtitle:  "完整聊天流 · Thread 抽屉 · 发消息 · 一键发给 AI",
			Badge:     "工作台",
			BadgeTone: "accent",
			Icon:      "chat",
			QuickAction: &godeplugin.ActionButton{
				ID:      "slack.openWorkspace",
				Label:   "打开工作台",
				Icon:    "play",
				Primary: true,
			},
		})
	}

	q := strings.ToLower(query)
	for _, ch := range page.Channels {
		if q != "" && !strings.Contains(strings.ToLower(ch.Name), q) && !strings.Contains(strings.ToLower(ch.ID), q) && !strings.Contains(strings.ToLower(ch.Topic), q) {
			continue
		}
		sub := ch.Topic
		if sub == "" {
			sub = ch.Purpose
		}
		if sub == "" {
			sub = ch.ID
		}
		badge := ""
		badgeTone := ""
		if ch.Pinned {
			badge = "★ 常用"
			badgeTone = "accent"
		} else if ch.Kind == "private" {
			badge = "私密"
		}
		pinLabel := "置顶到常用"
		if ch.Pinned {
			pinLabel = "取消置顶"
		}
		items = append(items, godeplugin.ViewItem{
			ID:          "ch:" + ch.ID,
			Title:       formatChannelDisplay(ch),
			Subtitle:    truncateRunes(sub, 64),
			Badge:       badge,
			BadgeTone:   badgeTone,
			Icon:        channelIcon(ch.Kind),
			DocumentURI: buildSlackChannelURI(ch.ID),
			QuickAction: &godeplugin.ActionButton{
				ID:      "slack.openWorkspace",
				Label:   "在工作台聊天",
				Icon:    "chat",
				Primary: true,
				Payload: ch.ID,
			},
			ContextActions: []godeplugin.ContextAction{
				{ID: "slack.openWorkspace", Label: "在工作台聊天", Payload: ch.ID},
				{ID: "slack.sendMessage", Label: "快捷发消息…", Payload: ch.ID},
				{ID: "slack.togglePin", Label: pinLabel, Payload: ch.ID},
			},
		})
	}

	res.Items = items
	if page.HasMore && page.NextCursor != "" {
		res.NextCursor = page.NextCursor
	}
	if len(items) == 0 {
		res.EmptyState = &godeplugin.EmptyState{
			Title:       "没有匹配的会话",
			Description: "清空筛选词或点击刷新重新同步频道列表。",
			ActionID:    "slack.refreshCache",
			ActionLabel: "刷新列表",
		}
	}
	return res, nil
}

func (p *SlackPlugin) querySearchSidebar(ctx context.Context, res godeplugin.ViewQueryResult, query string, refresh bool) (godeplugin.ViewQueryResult, error) {
	res.SearchPlaceholder = "输入关键词回车搜索 Slack 消息…"
	if query == "" {
		res.Local = true
		res.EmptyState = &godeplugin.EmptyState{
			Title:       "跨频道搜索 Slack 消息",
			Description: "在上方输入关键词（如工单号、报错信息或人名），支持搜索公开与私密频道。",
			ActionID:    "slack.openWorkspace",
			ActionLabel: "在工作台中搜索",
		}
		return res, nil
	}

	page, err := p.cachedSearch(ctx, query, 15, refresh)
	if err != nil {
		res.Problem = err.Error()
		res.EmptyState = &godeplugin.EmptyState{
			Title:       "搜索失败",
			Description: err.Error(),
		}
		return res, nil
	}

	items := make([]godeplugin.ViewItem, 0, len(page.Hits))
	for i, hit := range page.Hits {
		uri := buildSlackChannelURI(hit.ChannelID)
		if hit.ThreadTS != "" {
			uri = buildSlackThreadURI(hit.ChannelID, hit.ThreadTS)
		} else if hit.TS != "" && hit.ReplyCount > 0 {
			uri = buildSlackThreadURI(hit.ChannelID, hit.TS)
		}
		chLabel := hit.ChannelName
		if chLabel == "" {
			chLabel = hit.ChannelID
		}
		title := fmt.Sprintf("#%s · %s", chLabel, hit.Author)
		badge := hit.TimeText
		if hit.ReplyCount > 0 {
			badge = fmt.Sprintf("%d 回复", hit.ReplyCount)
		}
		payload := hit.ChannelID
		if hit.ThreadTS != "" {
			payload = hit.ChannelID + "|" + hit.ThreadTS
		} else if hit.TS != "" {
			payload = hit.ChannelID + "|" + hit.TS
		}
		items = append(items, godeplugin.ViewItem{
			ID:          fmt.Sprintf("hit:%d:%s:%s", i, hit.ChannelID, hit.TS),
			Title:       title,
			Subtitle:    truncateRunes(hit.Text, 84),
			Badge:       badge,
			BadgeTone:   "accent",
			Icon:        "search",
			DocumentURI: uri,
			QuickAction: &godeplugin.ActionButton{
				ID:      "slack.openWorkspace",
				Label:   "在工作台定位",
				Icon:    "chat",
				Primary: true,
				Payload: payload,
			},
			ContextActions: []godeplugin.ContextAction{
				{ID: "slack.openWorkspace", Label: "在工作台定位", Payload: payload},
				{ID: "slack.sendToAI", Label: "发给 AI 分析", Payload: payload},
			},
		})
	}
	res.Items = items
	if len(items) == 0 {
		res.EmptyState = &godeplugin.EmptyState{
			Title:       fmt.Sprintf("未找到包含 %q 的消息", query),
			Description: "试试更简短的关键词或工单号。",
		}
	}
	return res, nil
}

func channelIcon(kind string) string {
	switch kind {
	case "private":
		return "pin"
	case "im", "mpim":
		return "chat"
	default:
		return "folder"
	}
}
