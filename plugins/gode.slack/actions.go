package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func splitTargetPayload(payload string) (channelID, threadTS string) {
	ch, ts, _ := strings.Cut(strings.TrimSpace(payload), "|")
	return strings.TrimSpace(ch), strings.TrimSpace(ts)
}

func (p *SlackPlugin) ExecuteAction(ctx context.Context, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	switch params.ActionID {
	case "slack.openSettings":
		return godeplugin.ActionExecuteResult{OpenSettings: true}, nil

	case "slack.openWorkspace":
		chID, threadTS := splitTargetPayload(params.Payload)
		if chID == "" && params.DocumentURI != "" {
			if _, c, t, err := parseSlackDocumentURI(params.DocumentURI); err == nil {
				chID, threadTS = c, t
			}
		}
		if chID != "" {
			p.markRecent(chID)
		}
		p.setWorkspaceTarget(ctx, chID, threadTS)
		return godeplugin.ActionExecuteResult{
			OpenSurface: &godeplugin.SurfaceTarget{ProviderID: slackWorkspacePanel},
		}, nil

	case "slack.refreshCache":
		p.cache.Clear()
		p.refreshWorkspaceSessions(ctx)
		return godeplugin.ActionExecuteResult{
			RefreshView:     true,
			RefreshDocument: true,
			Toast:           "已清空本地 Slack 缓存，将重新拉取最新数据",
			ToastTone:       "ok",
		}, nil

	case "slack.togglePin":
		key := strings.TrimSpace(params.Payload)
		if key == "" {
			return godeplugin.ActionExecuteResult{Toast: "未指定频道", ToastTone: "warn"}, nil
		}
		pinned := p.togglePinWithRefresh(key, false)
		msg := "已取消置顶"
		if pinned {
			msg = "已置顶到常用列表顶部"
		}
		p.invalidateWorkspaceSessions()
		return godeplugin.ActionExecuteResult{
			RefreshView: true,
			Toast:       msg,
			ToastTone:   "ok",
		}, nil

	case "slack.moveUp", "slack.moveDown":
		chID, types := splitTargetPayload(params.Payload)
		if chID == "" {
			return godeplugin.ActionExecuteResult{Toast: "未指定会话", ToastTone: "warn"}, nil
		}
		if types == "" {
			types = "im,mpim"
		}
		delta := -1
		label := "已上移一位"
		if params.ActionID == "slack.moveDown" {
			delta = 1
			label = "已下移一位"
		}
		page, ok := p.cache.GetChannels(types)
		if !ok {
			var err error
			page, err = p.cachedRawListChannels(ctx, types, "", 30, false)
			if err != nil {
				return godeplugin.ActionExecuteResult{Toast: "排序失败: " + err.Error(), ToastTone: "error"}, nil
			}
		}
		org := p.organizeChannels(page, "default", false)
		if !p.moveChannelOrderWithRefresh(chID, org.Channels, delta, false) {
			return godeplugin.ActionExecuteResult{Toast: "已到达列表边界", ToastTone: "info"}, nil
		}
		p.invalidateWorkspaceSessions()
		return godeplugin.ActionExecuteResult{
			RefreshView: true,
			Toast:       label,
			ToastTone:   "ok",
		}, nil

	case "slack.hideChannel":
		chID := strings.TrimSpace(params.Payload)
		if chID == "" && params.DocumentURI != "" {
			if _, c, _, err := parseSlackDocumentURI(params.DocumentURI); err == nil {
				chID = c
			}
		}
		if chID == "" {
			return godeplugin.ActionExecuteResult{Toast: "未指定要隐藏的会话", ToastTone: "warn"}, nil
		}
		p.setChannelHiddenWithRefresh(chID, true, false)
		p.closeChannelInWorkspaces(chID)
		return godeplugin.ActionExecuteResult{
			RefreshView: true,
			Toast:       "已隐藏该会话（可在「已隐藏」筛选中随时恢复）",
			ToastTone:   "ok",
		}, nil

	case "slack.unhideChannel":
		chID := strings.TrimSpace(params.Payload)
		if chID == "" {
			return godeplugin.ActionExecuteResult{Toast: "未指定要恢复的会话", ToastTone: "warn"}, nil
		}
		p.setChannelHiddenWithRefresh(chID, false, false)
		p.invalidateWorkspaceSessions()
		return godeplugin.ActionExecuteResult{
			RefreshView: true,
			Toast:       "已恢复显示该会话",
			ToastTone:   "ok",
		}, nil

	case "slack.searchMessages":
		q := strings.TrimSpace(params.FormValues["query"])
		if q == "" {
			return godeplugin.ActionExecuteResult{
				OpenPromptForm: &godeplugin.PromptFormSpec{
					Title:          "搜索 Slack 消息",
					Description:    "支持跨公开与私密频道全文搜索。",
					SubmitLabel:    "搜索",
					SubmitActionID: "slack.searchMessages",
					Fields: []godeplugin.PromptFormField{
						{Key: "query", Label: "关键词", Type: "string", Placeholder: "例如：ENG-428 或 timeout", Required: true},
					},
				},
			}, nil
		}
		p.setWorkspaceSearch(ctx, q)
		return godeplugin.ActionExecuteResult{
			OpenSurface: &godeplugin.SurfaceTarget{ProviderID: slackWorkspacePanel},
		}, nil

	case "slack.sendMessage":
		chID := strings.TrimSpace(params.FormValues["channel"])
		if chID == "" {
			chID, _ = splitTargetPayload(params.Payload)
		}
		text := strings.TrimSpace(params.FormValues["text"])
		if chID == "" || text == "" {
			return godeplugin.ActionExecuteResult{
				OpenPromptForm: &godeplugin.PromptFormSpec{
					Title:          "发送 Slack 消息",
					Description:    "消息将发送到目标会话。",
					SubmitLabel:    "发送",
					SubmitActionID: "slack.sendMessage",
					DocumentURI:    params.DocumentURI,
					Payload:        chID,
					Fields: []godeplugin.PromptFormField{
						{Key: "channel", Label: "频道 / 私信 ID", Type: "string", Default: chID, Placeholder: "例如 C0BHJGF2S", Required: true},
						{Key: "text", Label: "消息内容", Type: "multiline", Placeholder: "支持基础 Markdown 与代码块…", Required: true},
					},
				},
			}, nil
		}
		b := p.getBackend()
		if b == nil || !b.Configured() {
			return godeplugin.ActionExecuteResult{Toast: "Slack 尚未配置", ToastTone: "error"}, nil
		}
		if _, err := b.SendMessage(ctx, chID, "", text); err != nil {
			return godeplugin.ActionExecuteResult{Toast: "发送失败: " + err.Error(), ToastTone: "error"}, nil
		}
		p.markRecent(chID)
		p.cache.InvalidateChannel(chID)
		p.invalidateWorkspaceSessions()
		return godeplugin.ActionExecuteResult{
			RefreshDocument: true,
			RefreshView:     true,
			Toast:           "消息已发送到 Slack",
			ToastTone:       "ok",
		}, nil

	case "slack.replyThread":
		chID, threadTS := splitTargetPayload(params.Payload)
		if chID == "" {
			chID = strings.TrimSpace(params.FormValues["channel"])
		}
		if threadTS == "" {
			threadTS = strings.TrimSpace(params.FormValues["thread_ts"])
		}
		text := strings.TrimSpace(params.FormValues["text"])
		if chID == "" || threadTS == "" || text == "" {
			return godeplugin.ActionExecuteResult{
				OpenPromptForm: &godeplugin.PromptFormSpec{
					Title:          "回复 Slack Thread",
					SubmitLabel:    "回复",
					SubmitActionID: "slack.replyThread",
					DocumentURI:    params.DocumentURI,
					Payload:        chID + "|" + threadTS,
					Fields: []godeplugin.PromptFormField{
						{Key: "channel", Label: "频道 ID", Type: "string", Default: chID, Required: true},
						{Key: "thread_ts", Label: "Thread TS", Type: "string", Default: threadTS, Required: true},
						{Key: "text", Label: "回复内容", Type: "multiline", Placeholder: "输入回复内容…", Required: true},
					},
				},
			}, nil
		}
		b := p.getBackend()
		if b == nil || !b.Configured() {
			return godeplugin.ActionExecuteResult{Toast: "Slack 尚未配置", ToastTone: "error"}, nil
		}
		if _, err := b.SendMessage(ctx, chID, threadTS, text); err != nil {
			return godeplugin.ActionExecuteResult{Toast: "回复失败: " + err.Error(), ToastTone: "error"}, nil
		}
		p.markRecent(chID)
		p.cache.InvalidateThread(chID, threadTS)
		p.cache.InvalidateChannel(chID)
		p.invalidateWorkspaceSessions()
		return godeplugin.ActionExecuteResult{
			RefreshDocument: true,
			Toast:           "已回复 Thread",
			ToastTone:       "ok",
		}, nil

	case "slack.sendToAI":
		chID, threadTS := splitTargetPayload(params.Payload)
		if chID == "" && params.DocumentURI != "" {
			if _, c, t, err := parseSlackDocumentURI(params.DocumentURI); err == nil {
				chID, threadTS = c, t
			}
		}
		if chID == "" {
			return godeplugin.ActionExecuteResult{Toast: "未指定要分析的 Slack 会话", ToastTone: "warn"}, nil
		}
		return p.buildAIHandoffAction(ctx, chID, threadTS)
	}

	return godeplugin.ActionExecuteResult{
		Toast:     "未知的 Slack 操作: " + params.ActionID,
		ToastTone: "warn",
	}, nil
}

func (p *SlackPlugin) buildAIHandoffAction(ctx context.Context, channelID, threadTS string) (godeplugin.ActionExecuteResult, error) {
	var page MessagePage
	var err error
	label := "Slack #" + channelID
	uri := buildSlackChannelURI(channelID)
	if threadTS != "" {
		page, err = p.cachedReadThread(ctx, channelID, threadTS, "", 40, false)
		uri = buildSlackThreadURI(channelID, threadTS)
		label = fmt.Sprintf("Slack Thread (%s)", channelID)
	} else {
		page, err = p.cachedReadChannel(ctx, channelID, "", 15, false)
	}
	if err != nil {
		return godeplugin.ActionExecuteResult{Toast: "读取 Slack 上下文失败: " + err.Error(), ToastTone: "error"}, nil
	}
	if page.ChannelName != "" {
		label = "Slack #" + page.ChannelName
		if threadTS != "" {
			label += " Thread"
		}
	}

	content := formatMessagesForAI(label, page.Messages)
	jiraKeys := extractJiraKeys(content)
	codeRefs := extractCodeRefs(content)

	var prompt strings.Builder
	prompt.WriteString("请结合附带的 Slack 讨论上下文进行分析，帮我定位核心问题、梳理结论并给出可执行的下一步方案。")
	if len(codeRefs) > 0 {
		prompt.WriteString("\n涉及代码路径：" + strings.Join(codeRefs, ", "))
	}
	if len(jiraKeys) > 0 {
		prompt.WriteString("\n关联 Jira 工单：" + strings.Join(jiraKeys, ", "))
	}

	return godeplugin.ActionExecuteResult{
		InvokeAI: &godeplugin.InvokeAISpec{
			Prompt: prompt.String(),
			Attachments: []godeplugin.WorkflowAttachmentSpec{
				{
					Kind:     "slack_discussion",
					Label:    label,
					URI:      uri,
					Content:  content,
					Selected: true,
				},
			},
			AutoSend: false,
		},
	}, nil
}

func formatMessagesForAI(title string, msgs []Message) string {
	var sb strings.Builder
	sb.WriteString("# " + title + "\n\n")
	for _, m := range msgs {
		sb.WriteString(fmt.Sprintf("- **%s** (%s, ts=%s):\n", m.Author, m.TimeText, m.TS))
		for _, line := range strings.Split(m.Text, "\n") {
			sb.WriteString("  " + line + "\n")
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}
