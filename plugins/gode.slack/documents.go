package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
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
	p.markRecent(channelID)
	var doc godeplugin.DocumentView
	if kind == "thread" {
		doc, err = p.openThreadDocument(ctx, channelID, threadTS, params.Refresh)
	} else {
		doc, err = p.openChannelDocument(ctx, channelID, params.Refresh)
	}
	if err != nil {
		return godeplugin.DocumentView{}, err
	}
	// Sync any open Slack workbench panel AFTER cache is populated so it hits
	// the cache instantaneously without triggering a second duplicate backend call.
	p.setWorkspaceTarget(ctx, channelID, threadTS)
	return doc, nil
}

func sortMessagesChronologically(msgs []Message) []Message {
	out := slices.Clone(msgs)
	sort.SliceStable(out, func(i, j int) bool {
		return compareSlackTS(out[i].TS, out[j].TS) < 0
	})
	return out
}

func dedupeMessagesChronologically(msgs []Message) []Message {
	sorted := sortMessagesChronologically(msgs)
	out := make([]Message, 0, len(sorted))
	seen := make(map[string]int, len(sorted))
	for _, m := range sorted {
		if m.TS != "" {
			if idx, ok := seen[m.TS]; ok {
				out[idx] = m
				continue
			}
			seen[m.TS] = len(out)
		}
		out = append(out, m)
	}
	return out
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
	displayTitle := "#" + chName
	if chMeta.ID != "" {
		displayTitle = formatChannelDisplay(chMeta)
	}

	visibleMsgs := sortMessagesChronologically(p.filterVisibleMessages(channelID, page.Messages))

	var md strings.Builder
	if chMeta.Topic != "" {
		md.WriteString("> " + chMeta.Topic + "\n\n")
	}

	allText := strings.Builder{}
	var linked []godeplugin.LinkedItem
	var comments []godeplugin.CommentItem

	if len(visibleMsgs) == 0 {
		md.WriteString("_该会话暂无可见消息。_\n")
	} else {
		for _, m := range visibleMsgs {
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
		{Label: "会话 ID", Value: channelID},
		{Label: "消息数", Value: fmt.Sprintf("%d 条", len(visibleMsgs)), Tone: "accent"},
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
		TabTitle:     truncateRunes(displayTitle, 24),
		Title:        displayTitle,
		KindBadge:    "Slack 会话",
		Meta:         meta,
		MarkdownBody: md.String(),
		LinkedItems:  linked,
		Comments:     comments,
		Actions: []godeplugin.ActionButton{
			{ID: "slack.openWorkspace", Label: "进入原生工作台聊天", Primary: true, Payload: channelID},
			{ID: "slack.sendMessage", Label: "发送消息", Payload: channelID},
			{ID: "slack.sendToAI", Label: "发给 AI 分析", Payload: channelID},
			{ID: "slack.hideChannel", Label: "隐藏此会话", Payload: channelID},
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

	visibleMsgs := sortMessagesChronologically(p.filterVisibleMessages(channelID, page.Messages))
	var md strings.Builder
	var comments []godeplugin.CommentItem
	allText := strings.Builder{}
	for i, m := range visibleMsgs {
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
		{Label: "所属会话", Value: "#" + chName},
		{Label: "Thread TS", Value: threadTS},
		{Label: "消息数", Value: fmt.Sprintf("%d 条", len(visibleMsgs)), Tone: "accent"},
	}
	if jiraKeys := extractJiraKeys(allText.String()); len(jiraKeys) > 0 {
		meta = append(meta, godeplugin.MetaItem{Label: "关联工单", Value: strings.Join(jiraKeys, ", "), Tone: "ok"})
	}

	payload := channelID + "|" + threadTS
	return godeplugin.DocumentView{
		URI:          buildSlackThreadURI(channelID, threadTS),
		TabTitle:     fmt.Sprintf("Thread · %s", truncateRunes(chName, 18)),
		Title:        fmt.Sprintf("Thread 讨论串 · %s", chName),
		KindBadge:    "Slack Thread",
		Meta:         meta,
		MarkdownBody: md.String(),
		Comments:     comments,
		LinkedItems: []godeplugin.LinkedItem{
			{
				ID:          channelID,
				Title:       "返回会话 " + chName,
				DocumentURI: buildSlackChannelURI(channelID),
			},
		},
		Actions: []godeplugin.ActionButton{
			{ID: "slack.openWorkspace", Label: "在工作台回复", Primary: true, Payload: payload},
			{ID: "slack.replyThread", Label: "快捷回复 Thread", Payload: payload},
			{ID: "slack.sendToAI", Label: "发给 AI 排查", Payload: payload},
		},
	}, nil
}
