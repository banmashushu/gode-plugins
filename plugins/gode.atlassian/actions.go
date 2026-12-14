package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

var branchSlugRe = regexp.MustCompile(`[^a-zA-Z0-9]+`)

func (p *AtlassianPlugin) ExecuteAction(ctx context.Context, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	switch params.ActionID {
	case "open_settings":
		return godeplugin.ActionExecuteResult{OpenSettings: true}, nil
	case "atlassian.oauthLogin":
		authURL, _, err := p.startOAuthLogin(ctx)
		if err != nil {
			return godeplugin.ActionExecuteResult{
				Toast:        err.Error(),
				ToastTone:    "error",
				OpenSettings: true,
			}, nil
		}
		return godeplugin.ActionExecuteResult{
			OpenURL:   authURL,
			Toast:     "已在浏览器打开 Atlassian 登录页，完成授权后将自动回传至 Gode",
			ToastTone: "info",
		}, nil
	case "atlassian.oauthLogout":
		p.cancelPendingOAuth()
		proxyURL := p.effectiveOAuthProxyURL()
		p.mu.Lock()
		p.oauthAccessToken = ""
		p.oauthRefreshToken = ""
		p.cloudID = ""
		p.account = ""
		if p.authMode == AuthModeOAuth2 {
			p.client = NewOAuthCloudClient(OAuthClientOptions{ProxyURL: proxyURL})
		}
		p.mu.Unlock()
		connected := false
		p.persistHostState(godeplugin.HostPersistStateParams{
			Config: map[string]string{
				"oauthCloudId":     "",
				"oauthExpiresAt":   "",
				"oauthAccountName": "",
			},
			DeleteSecrets: []string{"oauthAccessToken", "oauthRefreshToken"},
			StatusText:    "未登录",
			Connected:     &connected,
			RefreshViews:  true,
		})
		return godeplugin.ActionExecuteResult{
			Toast:       "已退出 Atlassian OAuth 登录并清除本地钥匙串令牌",
			ToastTone:   "ok",
			RefreshView: true,
		}, nil
	case "atlassian.oauthSwitchSite":
		return p.buildSwitchSitePrompt(ctx)
	case "oauth_switch_site_submit":
		return p.submitSwitchSite(ctx, params)
	case "open_browser":
		if strings.TrimSpace(params.Payload) != "" {
			return godeplugin.ActionExecuteResult{OpenURL: params.Payload}, nil
		}
		return godeplugin.ActionExecuteResult{}, nil
	case "copy_branch":
		parts := strings.SplitN(params.Payload, "|", 2)
		key, title := parts[0], ""
		if len(parts) == 2 {
			title = parts[1]
		}
		br := suggestBranch(key, title)
		return godeplugin.ActionExecuteResult{
			CopyText:  br,
			Toast:     "已复制分支名：" + br,
			ToastTone: "ok",
		}, nil
	case "refresh":
		return godeplugin.ActionExecuteResult{RefreshDocument: true}, nil
	case "atlassian.openIssue":
		return godeplugin.ActionExecuteResult{
			OpenPromptForm: &godeplugin.PromptFormSpec{
				Title:          "打开 Jira 工单",
				Description:    "输入 Jira 工单号（如 PROJ-123）或完整的 Atlassian Cloud 工单链接。",
				SubmitLabel:    "打开",
				SubmitActionID: "open_issue_submit",
				Fields: []godeplugin.PromptFormField{
					{Key: "issue", Label: "工单号或链接", Type: "string", Placeholder: "PROJ-123", Required: true},
				},
			},
		}, nil
	case "open_issue_submit":
		raw := strings.TrimSpace(params.FormValues["issue"])
		if raw == "" {
			return godeplugin.ActionExecuteResult{Toast: "请输入工单号", ToastTone: "warn"}, nil
		}
		if uri, ok := ParseAtlassianURL(raw); ok {
			return godeplugin.ActionExecuteResult{OpenDocumentURI: uri}, nil
		}
		return godeplugin.ActionExecuteResult{
			OpenDocumentURI: "gode-plugin://" + pluginID + "/jira/" + strings.ToUpper(raw),
		}, nil
	case "atlassian.searchDocs":
		return godeplugin.ActionExecuteResult{
			OpenPromptForm: &godeplugin.PromptFormSpec{
				Title:          "打开 Confluence 文档",
				Description:    "输入 Confluence 页面 ID 或页面链接。",
				SubmitLabel:    "打开",
				SubmitActionID: "open_doc_submit",
				Fields: []godeplugin.PromptFormField{
					{Key: "page", Label: "页面 ID 或链接", Type: "string", Placeholder: "123456789", Required: true},
				},
			},
		}, nil
	case "open_doc_submit":
		raw := strings.TrimSpace(params.FormValues["page"])
		if raw == "" {
			return godeplugin.ActionExecuteResult{Toast: "请输入页面 ID 或链接", ToastTone: "warn"}, nil
		}
		if uri, ok := ParseAtlassianURL(raw); ok {
			return godeplugin.ActionExecuteResult{OpenDocumentURI: uri}, nil
		}
		return godeplugin.ActionExecuteResult{
			OpenDocumentURI: "gode-plugin://" + pluginID + "/confluence/" + raw,
		}, nil
	}

	cl, _, _ := p.getClient()
	if cl == nil || !cl.Configured() {
		return godeplugin.ActionExecuteResult{
			Toast:        "请先配置 Atlassian Cloud 连接",
			ToastTone:    "warn",
			OpenSettings: true,
		}, nil
	}

	switch params.ActionID {
	case "run_task":
		key := resolveIssueKey(params)
		return p.buildWorkflowLaunch(ctx, cl, key)
	case "send_to_ai":
		key := resolveIssueKey(params)
		return p.buildJiraInvokeAI(ctx, cl, key)
	case "send_doc_to_ai":
		pageID := resolvePageID(params)
		return p.buildConfluenceInvokeAI(ctx, cl, pageID)
	case "transition":
		key := resolveIssueKey(params)
		return p.buildTransitionForm(ctx, cl, key)
	case "transition_submit":
		return p.submitTransition(ctx, cl, params)
	case "add_comment", "post_workflow_summary":
		key := resolveIssueKey(params)
		defaultBody := strings.TrimSpace(params.FormValues["defaultComment"])
		return godeplugin.ActionExecuteResult{
			OpenPromptForm: &godeplugin.PromptFormSpec{
				Title:          fmt.Sprintf("为 %s 添加 Jira 评论", key),
				Description:    "支持纯文本与代码块，确认后写入 Atlassian Cloud。",
				SubmitLabel:    "发表评论",
				SubmitActionID: "add_comment_submit",
				DocumentURI:    "gode-plugin://" + pluginID + "/jira/" + key,
				Payload:        key,
				Fields: []godeplugin.PromptFormField{
					{Key: "comment", Label: "评论内容", Type: "multiline", Default: defaultBody, Placeholder: "输入实现说明、测试结果或 PR 链接...", Required: true},
				},
			},
		}, nil
	case "add_comment_submit":
		key := resolveIssueKey(params)
		body := strings.TrimSpace(params.FormValues["comment"])
		if body == "" {
			return godeplugin.ActionExecuteResult{Toast: "评论内容不能为空", ToastTone: "warn"}, nil
		}
		if err := cl.AddJiraComment(ctx, key, body); err != nil {
			return godeplugin.ActionExecuteResult{Toast: "发表评论失败：" + err.Error(), ToastTone: "error"}, nil
		}
		return godeplugin.ActionExecuteResult{
			Toast:           fmt.Sprintf("已为 %s 发表评论", key),
			ToastTone:       "ok",
			RefreshDocument: true,
		}, nil
	default:
		return godeplugin.ActionExecuteResult{}, fmt.Errorf("unknown action %q", params.ActionID)
	}
}

func (p *AtlassianPlugin) buildWorkflowLaunch(ctx context.Context, cl *CloudClient, key string) (godeplugin.ActionExecuteResult, error) {
	doc, err := p.openJiraDocument(ctx, cl, key)
	if err != nil {
		return godeplugin.ActionExecuteResult{}, err
	}

	attachments := []godeplugin.WorkflowAttachmentSpec{
		{
			Kind:     "jira_issue",
			Label:    doc.TabTitle + " " + trimPrefixKey(doc.Title, key),
			URI:      doc.URI,
			Content:  formatIssueAttachment(doc),
			Selected: true,
		},
	}

	// Auto-fetch up to 4 linked Confluence technical design pages so the AI has full spec context.
	for i, linked := range doc.LinkedItems {
		if i >= 4 || !linked.AutoAttachForAI {
			continue
		}
		cDoc, err := p.openConfluenceDocument(ctx, cl, linked.ID)
		if err != nil {
			continue
		}
		body := truncateRunes(cDoc.MarkdownBody, 16000)
		attachments = append(attachments, godeplugin.WorkflowAttachmentSpec{
			Kind:     "confluence_doc",
			Label:    "Confluence: " + cDoc.Title,
			URI:      cDoc.URI,
			Content:  fmt.Sprintf("# %s\nURL: %s\n\n%s", cDoc.Title, cDoc.ExternalURL, body),
			Selected: true,
		})
	}

	prompt := fmt.Sprintf(
		"请根据附带的 Jira 工单 %s 及其关联的 Confluence 技术文档完成代码实现与对应单元测试：\n"+
			"1. 先定位受影响的模块与现有代码约定，制定清晰改动方案；\n"+
			"2. 完成代码修改并补充/更新单元测试；\n"+
			"3. 确保代码符合仓库规范并通过 go vet 与 go test。",
		key,
	)

	return godeplugin.ActionExecuteResult{
		OpenWorkflowDialog: &godeplugin.WorkflowLaunchSpec{
			Title:           doc.Title,
			IssueKey:        key,
			SuggestedBranch: suggestBranch(key, trimPrefixKey(doc.Title, key)),
			Prompt:          prompt,
			Attachments:     attachments,
			LinkedDocs:      doc.LinkedItems,
			DefaultTestPkg:  "./...",
			PostActionID:    "post_workflow_summary",
		},
	}, nil
}

func (p *AtlassianPlugin) buildJiraInvokeAI(ctx context.Context, cl *CloudClient, key string) (godeplugin.ActionExecuteResult, error) {
	wf, err := p.buildWorkflowLaunch(ctx, cl, key)
	if err != nil || wf.OpenWorkflowDialog == nil {
		return wf, err
	}
	return godeplugin.ActionExecuteResult{
		InvokeAI: &godeplugin.InvokeAISpec{
			Prompt:      wf.OpenWorkflowDialog.Prompt,
			Attachments: wf.OpenWorkflowDialog.Attachments,
			AutoSend:    false,
		},
	}, nil
}

func (p *AtlassianPlugin) buildConfluenceInvokeAI(ctx context.Context, cl *CloudClient, pageID string) (godeplugin.ActionExecuteResult, error) {
	doc, err := p.openConfluenceDocument(ctx, cl, pageID)
	if err != nil {
		return godeplugin.ActionExecuteResult{}, err
	}
	body := truncateRunes(doc.MarkdownBody, 16000)
	return godeplugin.ActionExecuteResult{
		InvokeAI: &godeplugin.InvokeAISpec{
			Prompt: fmt.Sprintf("请结合这份 Confluence 技术文档《%s》分析当前项目的实现方案：", doc.Title),
			Attachments: []godeplugin.WorkflowAttachmentSpec{
				{
					Kind:     "confluence_doc",
					Label:    "Confluence: " + doc.Title,
					URI:      doc.URI,
					Content:  fmt.Sprintf("# %s\nURL: %s\n\n%s", doc.Title, doc.ExternalURL, body),
					Selected: true,
				},
			},
			AutoSend: false,
		},
	}, nil
}

func (p *AtlassianPlugin) buildTransitionForm(ctx context.Context, cl *CloudClient, key string) (godeplugin.ActionExecuteResult, error) {
	trs, err := cl.GetJiraTransitions(ctx, key)
	if err != nil {
		return godeplugin.ActionExecuteResult{Toast: "获取状态列表失败：" + err.Error(), ToastTone: "error"}, nil
	}
	if len(trs) == 0 {
		return godeplugin.ActionExecuteResult{Toast: "该工单暂无可用状态转换", ToastTone: "info"}, nil
	}
	opts := make([]string, 0, len(trs))
	for _, tr := range trs {
		opts = append(opts, fmt.Sprintf("%s:%s (%s)", tr.ID, tr.Name, tr.To.Name))
	}
	return godeplugin.ActionExecuteResult{
		OpenPromptForm: &godeplugin.PromptFormSpec{
			Title:          fmt.Sprintf("变更 %s 状态", key),
			SubmitLabel:    "确认变更",
			SubmitActionID: "transition_submit",
			DocumentURI:    "gode-plugin://" + pluginID + "/jira/" + key,
			Payload:        key,
			Fields: []godeplugin.PromptFormField{
				{Key: "transition", Label: "目标状态", Type: "enum", Default: opts[0], Options: opts, Required: true},
			},
		},
	}, nil
}

func (p *AtlassianPlugin) submitTransition(ctx context.Context, cl *CloudClient, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	key := resolveIssueKey(params)
	raw := strings.TrimSpace(params.FormValues["transition"])
	trID := strings.SplitN(raw, ":", 2)[0]
	if trID == "" {
		return godeplugin.ActionExecuteResult{Toast: "请选择目标状态", ToastTone: "warn"}, nil
	}
	if err := cl.TransitionJiraIssue(ctx, key, trID); err != nil {
		return godeplugin.ActionExecuteResult{Toast: "状态变更失败：" + err.Error(), ToastTone: "error"}, nil
	}
	return godeplugin.ActionExecuteResult{
		Toast:           fmt.Sprintf("%s 状态已更新", key),
		ToastTone:       "ok",
		RefreshDocument: true,
		RefreshView:     true,
	}, nil
}

func formatIssueAttachment(doc godeplugin.DocumentView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", doc.Title)
	if doc.ExternalURL != "" {
		fmt.Fprintf(&b, "URL: %s\n", doc.ExternalURL)
	}
	for _, m := range doc.Meta {
		fmt.Fprintf(&b, "- %s: %s\n", m.Label, m.Value)
	}
	b.WriteString("\n## 需求描述\n\n")
	b.WriteString(doc.MarkdownBody)
	if len(doc.Comments) > 0 {
		b.WriteString("\n\n## 最近评论\n")
		start := 0
		if len(doc.Comments) > 5 {
			start = len(doc.Comments) - 5
		}
		for _, c := range doc.Comments[start:] {
			fmt.Fprintf(&b, "\n### %s (%s)\n%s\n", c.Author, c.CreatedAt, c.Markdown)
		}
	}
	return b.String()
}

func resolveIssueKey(params godeplugin.ActionExecuteParams) string {
	if k := strings.TrimSpace(params.Payload); k != "" {
		return k
	}
	if strings.Contains(params.DocumentURI, "/jira/") {
		return strings.TrimPrefix(params.DocumentURI[strings.Index(params.DocumentURI, "/jira/"):], "/jira/")
	}
	return strings.TrimPrefix(params.ItemID, "jira:")
}

func resolvePageID(params godeplugin.ActionExecuteParams) string {
	if id := strings.TrimSpace(params.Payload); id != "" {
		return id
	}
	if strings.Contains(params.DocumentURI, "/confluence/") {
		return strings.TrimPrefix(params.DocumentURI[strings.Index(params.DocumentURI, "/confluence/"):], "/confluence/")
	}
	return strings.TrimPrefix(params.ItemID, "page:")
}

func trimPrefixKey(title, key string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(title), key))
}

func suggestBranch(key, title string) string {
	k := strings.Trim(branchSlugRe.ReplaceAllString(strings.TrimSpace(key), "-"), "-")
	slug := strings.ToLower(strings.TrimSpace(title))
	slug = strings.Trim(branchSlugRe.ReplaceAllString(slug, "-"), "-")
	if len(slug) > 36 {
		slug = strings.TrimRight(slug[:36], "-")
	}
	switch {
	case k != "" && slug != "":
		return "feat/" + k + "-" + slug
	case k != "":
		return "feat/" + k
	default:
		return "feat/atlassian-task"
	}
}
