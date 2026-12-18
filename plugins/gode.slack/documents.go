package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func parseSlackDocumentURI(raw string) (kind, channelID, threadTS string, err error) {
	raw = strings.TrimSpace(raw)
	if chID, msgTS, tTS, ok := parseSlackPermalink(raw); ok {
		if tTS != "" {
			return "thread", chID, tTS, nil
		}
		if msgTS != "" {
			return "thread", chID, msgTS, nil
		}
		return "channel", chID, "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "slack" {
		return "", "", "", fmt.Errorf("不支持的 Slack 文档 URI: %q", raw)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch u.Host {
	case "channel":
		if len(parts) >= 1 && parts[0] != "" {
			return "channel", parts[0], "", nil
		}
	case "thread":
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return "thread", parts[0], parts[1], nil
		}
	}
	return "", "", "", fmt.Errorf("无效的 Slack URI: %q", raw)
}

func (p *SlackPlugin) OpenDocument(ctx context.Context, params godeplugin.DocumentOpenParams) (godeplugin.DocumentView, error) {
	kind, channelID, threadTS, err := parseSlackDocumentURI(params.URI)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}
	// If the Slack workbench panel is already open, sync it to this conversation as well.
	p.setWorkspaceTarget(ctx, channelID, threadTS)
	if kind == "thread" {
		return p.openThreadDocument(ctx, channelID, threadTS, params.Refresh)
	}
	return p.openChannelDocument(ctx, channelID, params.Refresh)
}

func (p *SlackPlugin) openChannelDocument(ctx context.Context, channelID string, refresh bool) (godeplugin.DocumentView, error) {
	page, err := p.cachedReadChannel(ctx, channelID, "", 25, refresh)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}

	chName := page.ChannelName
	var chMeta Channel
	if cached, ok := p.cache.LookupChannel(channelID); ok {
		chMeta = cached
		if chName == "" {
			chName = cached.Name
		}
	}
	if chName == "" {
		chName = channelID
	}

	var md strings.Builder
	if chMeta.Topic != "" {
		md.WriteString("> " + chMeta.Topic + "\n\n")
	}

	allText := strings.Builder{}
	var linked []godeplugin.LinkedItem
	var comments []godeplugin.CommentItem

	if len(page.Messages) == 0 {
		md.WriteString("_该频道暂无最近消息。_\n")
	} else {
		for _, m := range page.Messages {
			allText.WriteString(m.Text)
			allText.WriteByte('\n')
			header := fmt.Sprintf("### %s", m.Author)
			if m.TimeText != "" {
				header += fmt.Sprintf("  `%s`", m.TimeText)
			}
			md.WriteString(header + "\n\n")
			md.WriteString(m.Text + "\n\n")
			if len(m.Reactions) > 0 {
				var rs []string
				for _, r := range m.Reactions {
					rs = append(rs, fmt.Sprintf(":%s: %d", r.Name, r.Count))
				}
				md.WriteString("_" + strings.Join(rs, " · ") + "_\n\n")
			}
			if m.ReplyCount > 0 && m.TS != "" {
				linked = append(linked, godeplugin.LinkedItem{
					ID:          m.TS,
					Title:       fmt.Sprintf("Thread (%d 条回复) · %s", m.ReplyCount, m.Author),
					Subtitle:    truncateRunes(m.Text, 64),
					DocumentURI: buildSlackThreadURI(channelID, m.TS),
				})
			}
			comments = append(comments, godeplugin.CommentItem{
				ID:        m.TS,
				Author:    m.Author,
				CreatedAt: m.TimeText,
				Markdown:  m.Text,
			})
			md.WriteString("---\n\n")
		}
	}

	meta := []godeplugin.MetaItem{
		{Label: "频道 ID", Value: channelID},
		{Label: "消息数", Value: fmt.Sprintf("%d 条", len(page.Messages)), Tone: "accent"},
	}
	if b := p.getBackend(); b != nil {
		meta = append(meta, godeplugin.MetaItem{Label: "连接方式", Value: b.StatusLabel(), Tone: "ok"})
	}
	if jiraKeys := extractJiraKeys(allText.String()); len(jiraKeys) > 0 {
		meta = append(meta, godeplugin.MetaItem{Label: "关联工单", Value: strings.Join(jiraKeys, ", "), Tone: "ok"})
	}
	if codeRefs := extractCodeRefs(allText.String()); len(codeRefs) > 0 {
		meta = append(meta, godeplugin.MetaItem{Label: "涉及代码", Value: strings.Join(codeRefs, ", ")})
	}

	return godeplugin.DocumentView{
		URI:          buildSlackChannelURI(channelID),
		TabTitle:     "#" + chName,
		Title:        "#" + chName,
		KindBadge:    "Slack 频道",
		Meta:         meta,
		MarkdownBody: md.String(),
		LinkedItems:  linked,
		Comments:     comments,
		Actions: []godeplugin.ActionButton{
			{ID: "slack.openWorkspace", Label: "在工作台打开", Primary: true, Payload: channelID},
			{ID: "slack.sendMessage", Label: "发送消息", Payload: channelID},
			{ID: "slack.sendToAI", Label: "发给 AI 分析", Payload: channelID},
		},
	}, nil
}

func (p *SlackPlugin) openThreadDocument(ctx context.Context, channelID, threadTS string, refresh bool) (godeplugin.DocumentView, error) {
	page, err := p.cachedReadThread(ctx, channelID, threadTS, "", 40, refresh)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}

	chName := page.ChannelName
	if chName == "" {
		if cached, ok := p.cache.LookupChannel(channelID); ok {
			chName = cached.Name
		}
	}
	if chName == "" {
		chName = channelID
	}

	var md strings.Builder
	var comments []godeplugin.CommentItem
	allText := strings.Builder{}
	for i, m := range page.Messages {
		allText.WriteString(m.Text)
		allText.WriteByte('\n')
		if i == 0 {
			md.WriteString(fmt.Sprintf("**%s** · `%s`\n\n%s\n\n---\n\n", m.Author, m.TimeText, m.Text))
			continue
		}
		comments = append(comments, godeplugin.CommentItem{
			ID:        m.TS,
			Author:    m.Author,
			CreatedAt: m.TimeText,
			Markdown:  m.Text,
		})
		md.WriteString(fmt.Sprintf("#### %s `%s`\n\n%s\n\n", m.Author, m.TimeText, m.Text))
	}

	meta := []godeplugin.MetaItem{
		{Label: "所属频道", Value: "#" + chName},
		{Label: "Thread TS", Value: threadTS},
		{Label: "消息数", Value: fmt.Sprintf("%d 条", len(page.Messages)), Tone: "accent"},
	}
	if jiraKeys := extractJiraKeys(allText.String()); len(jiraKeys) > 0 {
		meta = append(meta, godeplugin.MetaItem{Label: "关联工单", Value: strings.Join(jiraKeys, ", "), Tone: "ok"})
	}

	payload := channelID + "|" + threadTS
	return godeplugin.DocumentView{
		URI:          buildSlackThreadURI(channelID, threadTS),
		TabTitle:     fmt.Sprintf("Thread · #%s", chName),
		Title:        fmt.Sprintf("Thread 讨论串 · #%s", chName),
		KindBadge:    "Slack Thread",
		Meta:         meta,
		MarkdownBody: md.String(),
		Comments:     comments,
		LinkedItems: []godeplugin.LinkedItem{
			{
				ID:          channelID,
				Title:       "返回频道 #" + chName,
				DocumentURI: buildSlackChannelURI(channelID),
			},
		},
		Actions: []godeplugin.ActionButton{
			{ID: "slack.openWorkspace", Label: "在工作台打开", Primary: true, Payload: payload},
			{ID: "slack.replyThread", Label: "回复 Thread", Payload: payload},
			{ID: "slack.sendToAI", Label: "发给 AI 排查", Payload: payload},
		},
	}, nil
}
