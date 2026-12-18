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
		payload := chID
		label := "打开链接所在频道 " + chID
		if threadTS != "" || msgTS != "" {
			ts := threadTS
			if ts == "" {
				ts = msgTS
			}
			uri = buildSlackThreadURI(chID, ts)
			payload = chID + "|" + ts
			label = fmt.Sprintf("打开链接所在 Thread (%s)", chID)
		}
		res.Items = []godeplugin.ViewItem{
			{
				ID:          "link:" + chID,
				Title:       label,
				Subtitle:    query,
				Badge:       "直达",
				BadgeTone:   "accent",
				Icon:        "globe",
				DocumentURI: uri,
				QuickAction: &godeplugin.ActionButton{
					ID:      "slack.openWorkspace",
					Label:   "在工作台聊天",
					Icon:    "play",
					Primary: true,
					Payload: payload,
				},
			},
		}
		return res, nil
	}

	switch tab {
	case "dms":
		return p.queryChannelsSidebar(ctx, res, "im,mpim", query, params.FilterID, params.Cursor, params.Refresh)
	case "search":
		return p.querySearchSidebar(ctx, res, query, params.Refresh)
	default:
		return p.queryChannelsSidebar(ctx, res, "public_channel,private_channel", query, params.FilterID, params.Cursor, params.Refresh)
	}
}

func (p *SlackPlugin) sidebarFiltersForTypes(types string) []godeplugin.ViewFilter {
	hiddenLabel := "已隐藏"
	if n := p.hiddenCount(); n > 0 {
		hiddenLabel = fmt.Sprintf("已隐藏 (%d)", n)
	}
	if types == "im,mpim" {
		return []godeplugin.ViewFilter{
			{ID: "default", Label: "私信优先"},
			{ID: "im_only", Label: "仅 1v1"},
			{ID: "mpim_only", Label: "仅群聊"},
			{ID: "pinned", Label: "已置顶"},
			{ID: "hidden", Label: hiddenLabel},
		}
	}
	return []godeplugin.ViewFilter{
		{ID: "default", Label: "默认"},
		{ID: "pinned", Label: "已置顶"},
		{ID: "alpha", Label: "按名称"},
		{ID: "hidden", Label: hiddenLabel},
	}
}

func (p *SlackPlugin) queryChannelsSidebar(ctx context.Context, res godeplugin.ViewQueryResult, types, query, filterID, cursor string, refresh bool) (godeplugin.ViewQueryResult, error) {
	if filterID == "" {
		filterID = "default"
	}
	res.Filters = p.sidebarFiltersForTypes(types)
	res.ActiveFilt = filterID

	if types == "im,mpim" {
		res.SearchPlaceholder = "筛选私信或群聊名称…"
	} else {
		res.SearchPlaceholder = "筛选频道名称，或粘贴 Slack 链接…"
	}

	// Fetch raw/cached page without filtering out hidden yet so "hidden" filter works smoothly.
	var rawPage ChannelPage
	var err error
	if cursor == "" && !refresh {
		if cached, ok := p.cache.GetChannels(types); ok {
			rawPage = cached
		}
	}
	if len(rawPage.Channels) == 0 && (cursor != "" || refresh || err == nil) {
		if _, ok := p.cache.GetChannels(types); !ok || cursor != "" || refresh {
			b := p.getBackend()
			rawPage, err = b.ListChannels(ctx, types, cursor, 30)
			if err != nil {
				res.Problem = err.Error()
				res.EmptyState = &godeplugin.EmptyState{
					Title:       "无法读取 Slack 会话",
					Description: err.Error(),
					ActionID:    "slack.openWorkspace",
					ActionLabel: "打开 Slack 工作台",
				}
				return res, nil
			}
			if cursor == "" {
				p.cache.PutChannels(types, rawPage)
			}
		}
	}

	page := p.organizeChannels(rawPage, filterID, filterID == "hidden")
	items := make([]godeplugin.ViewItem, 0, len(page.Channels)+1)
	if cursor == "" && filterID != "hidden" {
		items = append(items, godeplugin.ViewItem{
			ID:        "action:open_workspace",
			Title:     "打开原生 Slack 工作台",
			Subtitle:  "双栏原生聊天 · 排序/隐藏会话 · Thread · 发消息",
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
			if ch.Kind == "im" {
				sub = "点击右侧 ▶ 进入聊天 · 右键可排序/隐藏"
			} else {
				sub = ch.ID
			}
		}
		badge := ""
		badgeTone := ""
		if ch.Pinned {
			badge = "置顶"
			badgeTone = "accent"
		} else if ch.Kind == "private" {
			badge = "私密"
		} else if ch.Kind == "mpim" {
			badge = "群聊"
		}
		pinLabel := "★ 置顶到顶部"
		if ch.Pinned {
			pinLabel = "取消置顶"
		}

		ctxActions := []godeplugin.ContextAction{
			{ID: "slack.openWorkspace", Label: "在工作台聊天", Payload: ch.ID},
			{ID: "slack.sendMessage", Label: "快捷发消息…", Payload: ch.ID},
			{ID: "slack.togglePin", Label: pinLabel, Payload: ch.ID},
			{ID: "slack.moveUp", Label: "↑ 上移一位", Payload: ch.ID + "|" + types},
			{ID: "slack.moveDown", Label: "↓ 下移一位", Payload: ch.ID + "|" + types},
		}
		var quick *godeplugin.ActionButton
		if filterID == "hidden" {
			ctxActions = append(ctxActions, godeplugin.ContextAction{ID: "slack.unhideChannel", Label: "↩ 恢复显示", Payload: ch.ID})
			quick = &godeplugin.ActionButton{
				ID:      "slack.unhideChannel",
				Label:   "恢复显示",
				Icon:    "refresh",
				Primary: true,
				Payload: ch.ID,
			}
		} else {
			ctxActions = append(ctxActions, godeplugin.ContextAction{ID: "slack.hideChannel", Label: "✕ 隐藏此会话", Payload: ch.ID})
			quick = &godeplugin.ActionButton{
				ID:      "slack.openWorkspace",
				Label:   "直接进入聊天",
				Icon:    "play",
				Primary: true,
				Payload: ch.ID,
			}
		}

		icon := channelIcon(ch.Kind)
		if ch.Pinned {
			icon = "star"
		}

		items = append(items, godeplugin.ViewItem{
			ID:             "ch:" + ch.ID,
			Title:          formatChannelDisplay(ch),
			Subtitle:       truncateRunes(sub, 64),
			Badge:          badge,
			BadgeTone:      badgeTone,
			Icon:           icon,
			DocumentURI:    buildSlackChannelURI(ch.ID),
			QuickAction:    quick,
			ContextActions: ctxActions,
		})
	}

	res.Items = items
	if page.HasMore && page.NextCursor != "" && filterID != "hidden" {
		res.NextCursor = page.NextCursor
	}
	if len(items) == 0 {
		title := "没有匹配的会话"
		desc := "清空筛选词或点击刷新重新同步列表。"
		if filterID == "hidden" {
			title = "暂无已隐藏会话"
			desc = "右键任意频道或私信选择「隐藏此会话」，即可把它从日常列表中关掉。"
		} else if filterID == "pinned" {
			title = "暂无置顶会话"
			desc = "右键任意频道或私信选择「置顶到顶部」，或在工作台点置顶按钮。"
		}
		res.EmptyState = &godeplugin.EmptyState{
			Title:       title,
			Description: desc,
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
				Icon:    "play",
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
