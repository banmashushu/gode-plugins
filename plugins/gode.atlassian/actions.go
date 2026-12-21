package main

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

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
		p.oauthProfile = ""
		if p.authMode == AuthModeOAuth2 {
			p.client = NewOAuthCloudClient(OAuthClientOptions{ProxyURL: proxyURL})
		}
		p.mu.Unlock()
		p.resetWorkloadSessions(ctx)
		connected := false
		p.persistHostState(godeplugin.HostPersistStateParams{
			Config: map[string]string{
				"oauthCloudId":     "",
				"oauthExpiresAt":   "",
				"oauthAccountName": "",
				"oauthProfile":     "",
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
		rawURL := strings.TrimSpace(params.Payload)
		if rawURL == "" {
			return godeplugin.ActionExecuteResult{}, nil
		}
		u, err := url.Parse(rawURL)
		if err != nil || !u.IsAbs() || u.Host == "" || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") {
			return godeplugin.ActionExecuteResult{Toast: "已拦截不安全的外部链接", ToastTone: "warn"}, nil
		}
		return godeplugin.ActionExecuteResult{OpenURL: rawURL}, nil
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
	case "atlassian.jiraWorkspace", "open_workspace":
		rawPayload := strings.TrimSpace(params.Payload)
		targetKey := ""
		targetTab := ""
		if rawPayload != "" {
			if k, tab, hasPipe := strings.Cut(rawPayload, "|"); hasPipe {
				targetKey = strings.ToUpper(strings.TrimSpace(k))
				targetTab = strings.TrimSpace(tab)
			} else {
				targetKey = strings.ToUpper(rawPayload)
			}
		}
		if targetKey == "" {
			targetKey = resolveIssueKey(params)
		}
		p.setWorkspaceTargetTab(ctx, targetKey, targetTab)
		return godeplugin.ActionExecuteResult{
			OpenSurface: &godeplugin.SurfaceTarget{ProviderID: jiraWorkspacePanelID},
		}, nil
	case "open_workload_panel":
		raw := strings.TrimSpace(params.Payload)
		rawPeriod, rawDate, _ := strings.Cut(raw, "|")
		period, date := normalizeWorkloadTarget(rawPeriod, rawDate)
		if p.widgetsPanelEnabled() {
			p.setWorkloadTarget(ctx, period, date)
			return godeplugin.ActionExecuteResult{
				OpenSurface: &godeplugin.SurfaceTarget{ProviderID: workloadPanelID},
			}, nil
		}
		anchor, err := time.Parse(time.DateOnly, date)
		if err != nil {
			anchor = time.Now()
		}
		return godeplugin.ActionExecuteResult{
			OpenDocumentURI: workloadURI(period, anchor),
		}, nil
	case "open_legacy_issue":
		key := strings.ToUpper(strings.TrimSpace(resolveIssueKey(params)))
		if !jiraKeyExactRe.MatchString(key) {
			return godeplugin.ActionExecuteResult{Toast: "未找到有效的 Jira 工单号", ToastTone: "warn"}, nil
		}
		return godeplugin.ActionExecuteResult{
			OpenDocumentURI: "gode-plugin://" + pluginID + "/jira/" + key,
		}, nil
	case "open_confluence_doc":
		pageID := strings.TrimSpace(params.Payload)
		if !validWikiID(pageID) {
			return godeplugin.ActionExecuteResult{Toast: "未找到有效的 Confluence 文档 ID", ToastTone: "warn"}, nil
		}
		return godeplugin.ActionExecuteResult{
			OpenDocumentURI: "gode-plugin://" + pluginID + "/confluence/" + pageID,
		}, nil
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

	if strings.HasPrefix(params.ActionID, "sidebar.") {
		return p.sidebarAction(cl, params)
	}
	if strings.HasPrefix(params.ActionID, "time_") {
		res, err := p.executeTimeAction(ctx, cl, params)
		if err == nil && res.RefreshDocument {
			cl.documents.clear()
			key, _, _ := strings.Cut(params.Payload, "|")
			cl.jiraCache.invalidateIssue(key)
		}
		return res, err
	}
	if params.DeferContext {
		switch params.ActionID {
		case "run_task", "send_to_ai":
			key := resolveIssueKey(params)
			doc, _ := cl.documents.get(pluginRoot + "jira/" + key)
			if doc.Title == "" {
				if sum, ok := cl.jiraCache.getSummary(key, time.Now()); ok && sum.Summary != "" {
					doc.Title = sum.Key + " " + sum.Summary
				}
			}
			spec := workflowSpec(key, doc)
			if params.ActionID == "run_task" {
				return godeplugin.ActionExecuteResult{ContextPending: true, OpenWorkflowDialog: spec}, nil
			}
			return godeplugin.ActionExecuteResult{ContextPending: true, InvokeAI: &godeplugin.InvokeAISpec{Prompt: spec.Prompt}}, nil
		case "send_doc_to_ai":
			return godeplugin.ActionExecuteResult{ContextPending: true, InvokeAI: &godeplugin.InvokeAISpec{Prompt: confluencePrompt}}, nil
		}
	}
	switch params.ActionID {
	case "atlassian.workload":
		if p.widgetsPanelEnabled() {
			p.setWorkloadTarget(ctx, "week", time.Now().Format(time.DateOnly))
			return godeplugin.ActionExecuteResult{
				OpenSurface: &godeplugin.SurfaceTarget{ProviderID: workloadPanelID},
			}, nil
		}
		return godeplugin.ActionExecuteResult{OpenDocumentURI: workloadURI("week", time.Now())}, nil
	case "workload_today", "workload_prev", "workload_next", "workload_day", "workload_week", "workload_month":
		if !strings.HasPrefix(params.Payload, pluginRoot+"workload/") {
			return godeplugin.ActionExecuteResult{}, fmt.Errorf("无效的排期地址")
		}
		return godeplugin.ActionExecuteResult{OpenDocumentURI: params.Payload}, nil
	case "refine_plan":
		doc, err := p.openLocalPlan(ctx, cl, params.Payload, false)
		if err != nil {
			return godeplugin.ActionExecuteResult{}, err
		}
		return godeplugin.ActionExecuteResult{InvokeAI: &godeplugin.InvokeAISpec{
			Prompt:      "请结合当前仓库核实临时技术方案，细化修改位置、接口约定、边界场景、验证与回滚步骤。仅在当前对话中输出，禁止写入 Confluence 或 Jira，不要修改代码。",
			Attachments: []godeplugin.WorkflowAttachmentSpec{localPlanAttachment(doc)},
		}}, nil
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
	case "transition_submit", "transition_fields_submit":
		res, err := p.submitTransition(ctx, cl, params)
		if err == nil && res.RefreshDocument {
			key, _, _ := strings.Cut(params.Payload, "|")
			cl.jiraCache.invalidateIssue(key)
		}
		return res, err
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
		cl.jiraCache.invalidateIssue(key)
		return godeplugin.ActionExecuteResult{
			Toast:                      fmt.Sprintf("已为 %s 发表评论", key),
			RefreshTabs:                []string{"jira"},
			InvalidateDocumentPrefixes: []string{pluginRoot + "history/" + key, pluginRoot + "plan/" + key},
			ToastTone:                  "ok",
			RefreshDocument:            true,
		}, nil
	default:
		return godeplugin.ActionExecuteResult{}, fmt.Errorf("unknown action %q", params.ActionID)
	}
}

func workflowSpec(key string, doc godeplugin.DocumentView) *godeplugin.WorkflowLaunchSpec {
	title := doc.Title
	if title == "" {
		title = key
	}
	return &godeplugin.WorkflowLaunchSpec{
		Title: title, IssueKey: key, SuggestedBranch: suggestBranch(key, trimPrefixKey(title, key)),
		Prompt:         fmt.Sprintf("请根据 Jira 工单 %s 和附带的资料完成实现与单元测试。先对照当前代码核实方案，若缺少正式方案，请在本次对话中先拟定临时技术方案，写明改动范围、边界和验证步骤。禁止写入 Confluence，禁止将草稿发布到工单或外部系统。完成后运行 go vet 和 go test。", key),
		DefaultTestPkg: "./...", PostActionID: "post_workflow_summary",
	}
}

func localPlanAttachment(doc godeplugin.DocumentView) godeplugin.WorkflowAttachmentSpec {
	return godeplugin.WorkflowAttachmentSpec{Kind: "local_plan", Label: doc.TabTitle, URI: doc.URI, Content: doc.MarkdownBody, Selected: true}
}

func (p *AtlassianPlugin) buildWorkflowLaunch(ctx context.Context, cl *CloudClient, key string) (godeplugin.ActionExecuteResult, error) {
	doc, err := p.issueContext(ctx, cl, key)
	if err != nil {
		return godeplugin.ActionExecuteResult{}, err
	}
	spec := workflowSpec(key, doc)
	spec.LinkedDocs = doc.LinkedItems
	spec.Attachments = []godeplugin.WorkflowAttachmentSpec{{
		Kind: "jira_issue", Label: doc.Title, URI: doc.URI, Content: formatIssueAttachment(doc), Selected: true,
	}}
	// Resolve text only. Media and child pages are useful in the reader but
	// are not part of a workflow attachment. Preserve link order on completion.
	loadCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var slots [4]godeplugin.WorkflowAttachmentSpec
	var wg sync.WaitGroup
	n := 0
	for _, link := range doc.LinkedItems {
		if !link.AutoAttachForAI {
			continue
		}
		if n == len(slots) {
			break
		}
		idx := n
		n++
		if strings.HasPrefix(link.DocumentURI, pluginRoot+"plan/") {
			slots[idx] = localPlanAttachment(temporaryPlan(doc))
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			page, err := p.readConfluence(loadCtx, cl, link.ID, true)
			if err != nil {
				return
			}
			slots[idx] = godeplugin.WorkflowAttachmentSpec{
				Kind: "confluence_doc", Label: "Confluence: " + page.Title, URI: page.URI,
				Content: fmt.Sprintf("# %s\nURL: %s\n\n%s", page.Title, page.ExternalURL, truncateRunes(page.MarkdownBody, 16000)), Selected: true,
			}
		}()
	}
	wg.Wait()
	for _, att := range slots[:n] {
		if att.Kind != "" {
			spec.Attachments = append(spec.Attachments, att)
		}
	}
	out := godeplugin.ActionExecuteResult{OpenWorkflowDialog: spec}
	if len(spec.Attachments)-1 < n {
		out.Toast = "部分 Confluence 正文未能读取，可检查权限或重试"
		out.ToastTone = "warn"
		if len(spec.Attachments) == 1 {
			spec.Attachments = append(spec.Attachments, localPlanAttachment(temporaryPlan(doc)))
		}
	}
	return out, nil
}

func (p *AtlassianPlugin) buildJiraInvokeAI(ctx context.Context, cl *CloudClient, key string) (godeplugin.ActionExecuteResult, error) {
	wf, err := p.buildWorkflowLaunch(ctx, cl, key)
	if err != nil || wf.OpenWorkflowDialog == nil {
		return wf, err
	}
	return godeplugin.ActionExecuteResult{
		Toast: wf.Toast, ToastTone: wf.ToastTone,
		InvokeAI: &godeplugin.InvokeAISpec{
			Prompt:      wf.OpenWorkflowDialog.Prompt,
			Attachments: wf.OpenWorkflowDialog.Attachments,
			AutoSend:    false,
		},
	}, nil
}

const confluencePrompt = "请结合附带的 Confluence 技术文档分析当前项目的实现方案，禁止写入 Confluence。"

func (p *AtlassianPlugin) buildConfluenceInvokeAI(ctx context.Context, cl *CloudClient, pageID string) (godeplugin.ActionExecuteResult, error) {
	doc, err := p.readConfluence(ctx, cl, pageID, true)
	if err != nil {
		return godeplugin.ActionExecuteResult{}, err
	}
	body := truncateRunes(doc.MarkdownBody, 16000)
	return godeplugin.ActionExecuteResult{
		InvokeAI: &godeplugin.InvokeAISpec{
			Prompt: confluencePrompt,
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
