package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (p *AtlassianPlugin) OpenDocument(ctx context.Context, params godeplugin.DocumentOpenParams) (godeplugin.DocumentView, error) {
	cl, _, _ := p.getClient()
	if cl == nil || !cl.Configured() {
		return godeplugin.DocumentView{}, fmt.Errorf("请先配置 Atlassian Cloud 连接")
	}

	rawURI := strings.TrimSpace(params.URI)
	if strings.HasPrefix(rawURI, "http://") || strings.HasPrefix(rawURI, "https://") {
		if mapped, ok := ParseAtlassianURL(rawURI); ok {
			rawURI = mapped
		}
	}
	u, err := url.Parse(rawURI)
	if err != nil {
		return godeplugin.DocumentView{}, fmt.Errorf("无效的文档 URI: %w", err)
	}
	pathParts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(pathParts) < 2 {
		return godeplugin.DocumentView{}, fmt.Errorf("不支持的 Atlassian 文档路径: %q", u.Path)
	}
	switch pathParts[0] {
	case "jira":
		return p.openJiraDocument(ctx, cl, pathParts[1])
	case "confluence":
		return p.openConfluenceDocument(ctx, cl, pathParts[1])
	default:
		return godeplugin.DocumentView{}, fmt.Errorf("未知文档类型: %q", pathParts[0])
	}
}

func (p *AtlassianPlugin) openJiraDocument(ctx context.Context, cl *CloudClient, key string) (godeplugin.DocumentView, error) {
	issue, err := cl.GetJiraIssue(ctx, key)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}

	// Map Jira attachments by ID/filename -> authenticated asset proxy URI.
	attByID := map[string]string{}
	attByName := map[string]string{}
	for _, a := range issue.Fields.Attachment {
		if a.Content != "" {
			proxy := "gode-asset://" + pluginID + "/media?url=" + url.QueryEscape(a.Content)
			attByID[a.ID] = proxy
			attByName[strings.ToLower(a.Filename)] = proxy
		}
	}
	resolveMedia := func(id, alt string) string {
		if u, ok := attByID[id]; ok {
			return u
		}
		if u, ok := attByName[strings.ToLower(alt)]; ok {
			return u
		}
		return ""
	}

	descMD := ADFToMarkdown(issue.Fields.Description, resolveMedia)
	if descMD == "" {
		descMD = "_（该工单暂无描述）_"
	}

	var comments []godeplugin.CommentItem
	var allText strings.Builder
	allText.WriteString(descMD)
	allText.WriteString("\n")
	if issue.Fields.Comment != nil {
		for _, cm := range issue.Fields.Comment.Comments {
			body := ADFToMarkdown(cm.Body, resolveMedia)
			allText.WriteString(body)
			allText.WriteString("\n")
			comments = append(comments, godeplugin.CommentItem{
				ID:        cm.ID,
				Author:    cm.Author.DisplayName,
				CreatedAt: shortTime(cm.Created),
				Markdown:  body,
			})
		}
	}

	// Discover linked Confluence pages from both /remotelink and inline links.
	linkedMap := map[string]godeplugin.LinkedItem{}
	var linkedOrder []string
	addLinked := func(pageID, title, extURL string) {
		if pageID == "" {
			return
		}
		if _, exists := linkedMap[pageID]; exists {
			return
		}
		if title == "" {
			title = "Confluence Page #" + pageID
		}
		linkedMap[pageID] = godeplugin.LinkedItem{
			ID:              pageID,
			Title:           title,
			Subtitle:        "Confluence 关联文档",
			DocumentURI:     "gode-plugin://" + pluginID + "/confluence/" + pageID,
			ExternalURL:     extURL,
			AutoAttachForAI: true,
		}
		linkedOrder = append(linkedOrder, pageID)
	}
	if rlinks, err := cl.GetJiraRemoteLinks(ctx, key); err == nil {
		for _, rl := range rlinks {
			ids := ExtractConfluencePageIDs(rl.Object.URL)
			for _, pid := range ids {
				addLinked(pid, rl.Object.Title, rl.Object.URL)
			}
		}
	}
	for _, pid := range ExtractConfluencePageIDs(allText.String()) {
		addLinked(pid, "", cl.SiteURL+"/wiki/pages/viewpage.action?pageId="+pid)
	}
	linked := make([]godeplugin.LinkedItem, 0, len(linkedOrder))
	for _, pid := range linkedOrder {
		linked = append(linked, linkedMap[pid])
	}

	meta := []godeplugin.MetaItem{
		{Label: "状态", Value: issue.Fields.Status.Name, Tone: statusTone(issue.Fields.Status.StatusCategory.Key)},
	}
	if issue.Fields.Priority != nil && issue.Fields.Priority.Name != "" {
		tone := ""
		if strings.Contains(strings.ToLower(issue.Fields.Priority.Name), "high") || strings.Contains(strings.ToLower(issue.Fields.Priority.Name), "highest") {
			tone = "warn"
		}
		meta = append(meta, godeplugin.MetaItem{Label: "优先级", Value: issue.Fields.Priority.Name, Tone: tone})
	}
	if issue.Fields.Assignee != nil && issue.Fields.Assignee.DisplayName != "" {
		meta = append(meta, godeplugin.MetaItem{Label: "经办人", Value: issue.Fields.Assignee.DisplayName})
	}
	if len(issue.Fields.Labels) > 0 {
		meta = append(meta, godeplugin.MetaItem{Label: "标签", Value: strings.Join(issue.Fields.Labels, ", ")})
	}
	if issue.Fields.Updated != "" {
		meta = append(meta, godeplugin.MetaItem{Label: "更新", Value: shortTime(issue.Fields.Updated)})
	}

	kindBadge := "Jira"
	if issue.Fields.IssueType.Name != "" {
		kindBadge = "Jira · " + issue.Fields.IssueType.Name
	}

	return godeplugin.DocumentView{
		URI:         "gode-plugin://" + pluginID + "/jira/" + issue.Key,
		TabTitle:    issue.Key,
		Title:       issue.Key + " " + issue.Fields.Summary,
		KindBadge:   kindBadge,
		ExternalURL: cl.SiteURL + "/browse/" + issue.Key,
		Meta:        meta,
		Actions: []godeplugin.ActionButton{
			{ID: "run_task", Label: "一键执行任务", Primary: true, Icon: "play", Payload: issue.Key},
			{ID: "send_to_ai", Label: "发送到 AI 对话", Icon: "chat", Payload: issue.Key},
			{ID: "transition", Label: "变更状态", Payload: issue.Key},
			{ID: "add_comment", Label: "添加评论", Payload: issue.Key},
			{ID: "refresh", Label: "刷新", Payload: issue.Key},
		},
		MarkdownBody: descMD,
		LinkedItems:  linked,
		Comments:     comments,
	}, nil
}

func (p *AtlassianPlugin) openConfluenceDocument(ctx context.Context, cl *CloudClient, pageID string) (godeplugin.DocumentView, error) {
	page, err := cl.GetConfluencePage(ctx, pageID)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}

	attByID := map[string]string{}
	attByTitle := map[string]string{}
	if atts, err := cl.ListConfluenceAttachments(ctx, pageID); err == nil {
		for _, a := range atts {
			dl := a.DownloadLink
			if dl == "" {
				continue
			}
			dl = joinWikiURL(cl.SiteURL, dl)
			proxy := "gode-asset://" + pluginID + "/media?url=" + url.QueryEscape(dl)
			if a.FileID != "" {
				attByID[a.FileID] = proxy
			}
			attByID[a.ID] = proxy
			attByTitle[strings.ToLower(a.Title)] = proxy
		}
	}
	resolveMedia := func(id, alt string) string {
		if u, ok := attByID[id]; ok {
			return u
		}
		if u, ok := attByTitle[strings.ToLower(alt)]; ok {
			return u
		}
		return ""
	}

	var md string
	if page.Body != nil && page.Body.AtlasDocFormat != nil && hasNonEmptyADF(page.Body.AtlasDocFormat.Value) {
		md = ADFToMarkdown(page.Body.AtlasDocFormat.Value, resolveMedia)
	} else if page.Body != nil && page.Body.Storage != nil && page.Body.Storage.Value != "" {
		md = StorageHTMLToMarkdown(page.Body.Storage.Value)
	}
	if md == "" {
		md = "_（该文档暂无正文内容）_"
	}

	var linked []godeplugin.LinkedItem
	if children, err := cl.ListPageChildren(ctx, pageID, 20); err == nil {
		for _, ch := range children {
			linked = append(linked, godeplugin.LinkedItem{
				ID:          ch.ID,
				Title:       ch.Title,
				Subtitle:    "Confluence 子文档",
				DocumentURI: "gode-plugin://" + pluginID + "/confluence/" + ch.ID,
			})
		}
	}

	var meta []godeplugin.MetaItem
	if page.Version != nil {
		meta = append(meta, godeplugin.MetaItem{Label: "版本", Value: fmt.Sprintf("v%d", page.Version.Number)})
		if page.Version.CreatedAt != "" {
			meta = append(meta, godeplugin.MetaItem{Label: "更新", Value: shortTime(page.Version.CreatedAt)})
		}
	}

	extURL := cl.SiteURL + "/wiki/pages/viewpage.action?pageId=" + page.ID
	if page.Links.WebUI != "" {
		extURL = joinWikiURL(cl.SiteURL, page.Links.WebUI)
	}

	tabTitle := page.Title
	if len([]rune(tabTitle)) > 24 {
		tabTitle = string([]rune(tabTitle)[:24]) + "…"
	}

	return godeplugin.DocumentView{
		URI:         "gode-plugin://" + pluginID + "/confluence/" + page.ID,
		TabTitle:    tabTitle,
		Title:       page.Title,
		KindBadge:   "Confluence",
		ExternalURL: extURL,
		Meta:        meta,
		Actions: []godeplugin.ActionButton{
			{ID: "send_doc_to_ai", Label: "发送到 AI 对话", Primary: true, Icon: "chat", Payload: page.ID},
			{ID: "refresh", Label: "刷新", Payload: page.ID},
		},
		MarkdownBody: md,
		LinkedItems:  linked,
	}, nil
}

func joinWikiURL(siteURL, rawPath string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return siteURL
	}
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if strings.HasPrefix(p, "/wiki/") || p == "/wiki" {
		return siteURL + p
	}
	return siteURL + "/wiki" + p
}

func shortTime(iso string) string {
	iso = strings.TrimSpace(iso)
	if len(iso) >= 16 {
		return strings.ReplaceAll(iso[:16], "T", " ")
	}
	return iso
}
