package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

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
	case "workload":
		if len(pathParts) != 3 {
			return godeplugin.DocumentView{}, fmt.Errorf("请指定工时周期和日期")
		}
		return p.openWorkloadDocument(ctx, cl, pathParts[1], pathParts[2])
	case "time", "history":
		return p.openTimeDocument(ctx, cl, pathParts[0], pathParts[1])
	case "plan":
		return p.openLocalPlan(ctx, cl, pathParts[1], params.Refresh)
	case "jira":
		doc, err := p.openJiraDocument(ctx, cl, pathParts[1])
		if err == nil {
			p.recordIssue(cl, doc)
		}
		return doc, err
	case "confluence":
		doc, err := p.openConfluenceDocument(ctx, cl, pathParts[1])
		if err == nil {
			p.recordReading(cl, &doc)
		}
		return doc, err
	default:
		return godeplugin.DocumentView{}, fmt.Errorf("未知文档类型: %q", pathParts[0])
	}
}

func (p *AtlassianPlugin) openJiraDocument(ctx context.Context, cl *CloudClient, key string) (godeplugin.DocumentView, error) {
	linksCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	type remoteResult struct {
		links []JiraRemoteLink
		err   error
	}
	remote := make(chan remoteResult, 1)
	go func() {
		links, err := cl.GetJiraRemoteLinks(linksCtx, key)
		remote <- remoteResult{links, err}
	}()
	p.mu.RLock()
	startField := cmp.Or(p.workloadConfig.startField, "10015")
	p.mu.RUnlock()
	issue, err := cl.jiraDetails(ctx, key, startField)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}

	type childResult struct {
		page JiraSearchPage
		err  error
	}
	var childCh chan childResult
	if len(issue.Fields.Subtasks) > 0 || isEpicIssueType(issue.Fields.IssueType) {
		childCh = make(chan childResult, 1)
		childCtx, childCancel := context.WithTimeout(ctx, 4*time.Second)
		defer childCancel()
		go func() {
			page, err := cl.SearchJiraChildren(childCtx, issue.Key, "", 50)
			childCh <- childResult{page: page, err: err}
		}()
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
			SidebarTab:      "confluence",
			ID:              pageID,
			Title:           title,
			Subtitle:        "Confluence 关联文档",
			DocumentURI:     "gode-plugin://" + pluginID + "/confluence/" + pageID,
			ExternalURL:     extURL,
			AutoAttachForAI: true,
		}
		linkedOrder = append(linkedOrder, pageID)
	}
	rlinks := <-remote
	if rlinks.err == nil {
		for _, rl := range rlinks.links {
			ids := ExtractConfluencePageIDs(rl.Object.URL)
			for _, pid := range ids {
				addLinked(pid, rl.Object.Title, rl.Object.URL)
			}
		}
	}
	for _, pid := range ExtractConfluencePageIDs(allText.String()) {
		addLinked(pid, "", cl.SiteURL+"/wiki/pages/viewpage.action?pageId="+pid)
	}
	// Keep explicit links. Look for parent Story remote links and smart CQL
	// search as well if the issue doesn't already link a formal design doc.
	hasPlan := false
	for _, item := range linkedMap {
		if designTitle.MatchString(item.Title) {
			hasPlan = true
			break
		}
	}
	if !hasPlan && issue.Fields.Parent != nil {
		parentKey := strings.ToUpper(strings.TrimSpace(issue.Fields.Parent.Key))
		if jiraKeyExactRe.MatchString(parentKey) && !strings.EqualFold(parentKey, issue.Key) {
			parentLinks, ok := cl.jiraCache.getRemoteLinks(parentKey, time.Now())
			if !ok {
				pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
				if fetched, pErr := cl.GetJiraRemoteLinks(pCtx, parentKey); pErr == nil {
					parentLinks = fetched
					cl.jiraCache.putRemoteLinks(parentKey, fetched, time.Now())
				}
				pCancel()
			}
			for _, rl := range parentLinks {
				for _, pid := range ExtractConfluencePageIDs(rl.Object.URL) {
					prevCount := len(linkedOrder)
					addLinked(pid, rl.Object.Title, rl.Object.URL)
					if len(linkedOrder) > prevCount {
						item := linkedMap[pid]
						item.Subtitle = "父工单 Confluence 关联文档"
						item.AutoAttachForAI = designTitle.MatchString(item.Title) || strings.HasPrefix(item.Title, "Confluence Page #")
						linkedMap[pid] = item
					}
					if designTitle.MatchString(linkedMap[pid].Title) {
						hasPlan = true
					}
				}
			}
		}
	}
	if !hasPlan {
		searchCtx, stop := context.WithTimeout(ctx, 4*time.Second)
		found, incomplete := p.findPlans(searchCtx, cl, issue)
		stop()
		for _, pg := range found {
			ext := cl.SiteURL + "/wiki/pages/viewpage.action?pageId=" + pg.ID
			if pg.Links.WebUI != "" {
				ext = joinWikiURL(cl.SiteURL, pg.Links.WebUI)
			}
			addLinked(pg.ID, pg.Title, ext)
			item := linkedMap[pg.ID]
			item.Title = pg.Title
			item.Subtitle = "Confluence · 自动匹配的技术方案"
			linkedMap[pg.ID] = item
		}
		if len(found) == 0 {
			reason := "未找到匹配的技术方案，仅本地可见"
			if incomplete || rlinks.err != nil {
				reason = "文档检索未完成，可刷新重试。草稿仅本地可见"
			}
			linkedOrder = append([]string{"draft"}, linkedOrder...)
			linkedMap["draft"] = godeplugin.LinkedItem{ID: issue.Key, Title: issue.Key + " · 本地临时技术方案", Subtitle: reason, DocumentURI: pluginRoot + "plan/" + issue.Key, AutoAttachForAI: true}
		}
	}
	linked := make([]godeplugin.LinkedItem, 0, len(linkedOrder))
	for _, pid := range linkedOrder {
		linked = append(linked, linkedMap[pid])
	}

	// Prefer plans over supplemental pages when the workflow attachment limit applies.
	sort.SliceStable(linked, func(i, j int) bool {
		return designTitle.MatchString(linked[i].Title) && !designTitle.MatchString(linked[j].Title)
	})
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
	if reporter := issue.Fields.Reporter; reporter != nil && reporter.DisplayName != "" {
		meta = append(meta, godeplugin.MetaItem{Label: "报告人", Value: reporter.DisplayName})
	}
	for _, field := range []godeplugin.MetaItem{{Label: "迭代", Value: issue.Sprint}, {Label: "开始日期", Value: issue.StartDate}, {Label: "截止日期", Value: issue.Fields.DueDate}} {
		if field.Value != "" {
			meta = append(meta, field)
		}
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

	doc := godeplugin.DocumentView{
		URI:         "gode-plugin://" + pluginID + "/jira/" + issue.Key,
		TabTitle:    issue.Key,
		Title:       issue.Key + " " + issue.Fields.Summary,
		KindBadge:   kindBadge,
		ExternalURL: cl.SiteURL + "/browse/" + issue.Key,
		Meta:        meta,
		Actions: []godeplugin.ActionButton{
			{ID: "run_task", Label: "一键执行任务", Primary: true, Icon: "play", Payload: issue.Key},
			{ID: "send_to_ai", Label: "发送到 AI 对话", Icon: "chat", Payload: issue.Key},
			{ID: "open_workspace", Label: "父子任务视图", Payload: issue.Key},
			{ID: "transition", Label: "变更状态", Payload: issue.Key},
			{ID: "time_log", Label: "登记工时", Icon: "clock", Payload: issue.Key + "|" + issue.worklogDefault()},
			{ID: "add_comment", Label: "添加评论", Payload: issue.Key},
			{ID: "atlassian.workload", Label: "查看排期", Icon: "calendar"},
			{ID: "refresh", Label: "刷新", Payload: issue.Key},
		},
		MarkdownBody: descMD,
		LinkedItems:  linked,
		Comments:     comments,
	}
	addJiraTimeDetails(&doc, issue)
	doc.Details = issueDetails(issue)
	doc.Details.ProgressActionID = "time_log"
	addJiraParent(&doc, issue, cl.SiteURL)
	var children []JiraIssue
	var hasMoreChildren bool
	if childCh != nil {
		res := <-childCh
		if res.err == nil {
			children = mergeJiraChildren(res.page.Issues, issue.Fields.Subtasks, issue.Key)
			hasMoreChildren = res.page.NextPageToken != "" || (res.page.IsLast != nil && !*res.page.IsLast)
		} else {
			children = mergeJiraChildren(nil, issue.Fields.Subtasks, issue.Key)
		}
	}
	addJiraChildren(&doc, issue, children, hasMoreChildren, cl.SiteURL)
	cl.documents.put(doc)
	return doc, nil
}

// Parent navigation belongs to the issue, not the list of plans attached to AI.
// Keep a link in the body even when the details pane is closed.
func addJiraParent(doc *godeplugin.DocumentView, issue JiraIssue, siteURL string) {
	parent := issue.Fields.Parent
	if parent == nil {
		return
	}
	key := strings.ToUpper(strings.TrimSpace(parent.Key))
	if !jiraKeyExactRe.MatchString(key) || strings.EqualFold(key, issue.Key) {
		return
	}
	link := godeplugin.LinkedItem{
		ID: key, Title: "父任务 · " + key, Subtitle: strings.TrimSpace(parent.Fields.Summary),
		DocumentURI: jiraTimeURI("jira", key), ExternalURL: siteURL + "/browse/" + key, SidebarTab: "jira",
	}
	doc.Details.Related = append(doc.Details.Related, link)
	label := key
	if link.Subtitle != "" {
		label += " · " + jiraTimeText(link.Subtitle)
	}
	doc.MarkdownBody = fmt.Sprintf("**父任务** [%s](%s)\n\n%s", label, link.DocumentURI, doc.MarkdownBody)
}

func jiraTableText(s string) string {
	return strings.ReplaceAll(jiraTimeText(s), "|", "\\|")
}

// Child issue navigation belongs to the issue (Details.Related + body table),
// keeping doc.LinkedItems strictly for AI-attached technical specs/plans.
func addJiraChildren(doc *godeplugin.DocumentView, issue JiraIssue, children []JiraIssue, hasMore bool, siteURL string) {
	if len(children) == 0 {
		return
	}
	epic := isEpicIssueType(issue.Fields.IssueType)
	heading := "子任务"
	defaultPrefix := "子任务"
	if epic {
		heading = "子工单"
		defaultPrefix = "子工单"
	}

	done := 0
	for _, ch := range children {
		if isJiraStatusDone(ch.Fields.Status) {
			done++
		}
	}
	pct := done * 100 / len(children)

	var b strings.Builder
	fmt.Fprintf(&b, "\n\n## %s（%d/%d 已完成 · %d%%）\n\n", heading, done, len(children), pct)
	b.WriteString("| 工单 | 标题 | 状态 | 经办人 | 截止 / 剩余 |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")

	for _, ch := range children {
		chKey := strings.ToUpper(strings.TrimSpace(ch.Key))
		if !jiraKeyExactRe.MatchString(chKey) || strings.EqualFold(chKey, issue.Key) {
			continue
		}
		uri := jiraTimeURI("jira", chKey)
		extURL := siteURL + "/browse/" + chKey
		statusName := strings.TrimSpace(ch.Fields.Status.Name)
		doneMark := isJiraStatusDone(ch.Fields.Status)

		prefix := defaultPrefix
		if epic && strings.TrimSpace(ch.Fields.IssueType.Name) != "" {
			prefix = strings.TrimSpace(ch.Fields.IssueType.Name)
		}
		relTitle := prefix + " · " + chKey
		if statusName != "" {
			relTitle += " · " + statusName
		}
		var subParts []string
		if summary := strings.TrimSpace(ch.Fields.Summary); summary != "" {
			subParts = append(subParts, summary)
		}
		assignee := ""
		if ch.Fields.Assignee != nil {
			assignee = strings.TrimSpace(ch.Fields.Assignee.DisplayName)
			if assignee != "" {
				subParts = append(subParts, assignee)
			}
		}
		doc.Details.Related = append(doc.Details.Related, godeplugin.LinkedItem{
			ID:          chKey,
			Title:       relTitle,
			Subtitle:    strings.Join(subParts, " · "),
			DocumentURI: uri,
			ExternalURL: extURL,
			SidebarTab:  "jira",
		})

		summaryCell := jiraTableText(ch.Fields.Summary)
		if summaryCell == "" {
			summaryCell = "—"
		}
		statusCell := jiraTableText(statusName)
		if statusCell == "" {
			statusCell = "—"
		} else if doneMark {
			statusCell = "✓ " + statusCell
		}
		assigneeCell := jiraTableText(assignee)
		if assigneeCell == "" {
			assigneeCell = "—"
		}
		var timing []string
		if due := strings.TrimSpace(ch.Fields.DueDate); due != "" {
			timing = append(timing, jiraTableText(due))
		}
		if !doneMark {
			if left := jiraTimeDuration(ch.Fields.TimeTracking.RemainingEstimate, cmp.Or(ch.Fields.TimeTracking.RemainingEstimateSeconds, ch.Fields.TimeEstimate)); left != "" {
				timing = append(timing, "余 "+jiraTableText(left))
			}
		}
		timingCell := "—"
		if len(timing) > 0 {
			timingCell = strings.Join(timing, " · ")
		}

		fmt.Fprintf(&b, "| [%s](%s) | %s | %s | %s | %s |\n", chKey, uri, summaryCell, statusCell, assigneeCell, timingCell)
	}
	if hasMore {
		fmt.Fprintf(&b, "\n_（仅展示前 %d 条，其余可在侧边栏展开或点击右上角在浏览器查看）_\n", len(children))
	}
	doc.MarkdownBody += b.String()
}

func (p *AtlassianPlugin) openConfluenceDocument(ctx context.Context, cl *CloudClient, pageID string) (godeplugin.DocumentView, error) {
	return p.readConfluence(ctx, cl, pageID, false)
}

func (p *AtlassianPlugin) readConfluence(ctx context.Context, cl *CloudClient, pageID string, textOnly bool) (godeplugin.DocumentView, error) {
	if textOnly {
		if doc, ok := cl.documents.get(pluginRoot + "confluence/" + pageID); ok {
			return doc, nil
		}
	}
	page, err := cl.GetConfluencePage(ctx, pageID)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}

	attByID := map[string]string{}
	attByTitle := map[string]string{}
	if !textOnly {
		atts, _ := cl.ListConfluenceAttachments(ctx, pageID)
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
	if md == "" && textOnly {
		return godeplugin.DocumentView{}, fmt.Errorf("Confluence 页面没有可供 AI 读取的正文")
	}
	if md == "" {
		md = "_（该文档暂无正文内容）_"
	}

	var linked []godeplugin.LinkedItem
	if !textOnly {
		children, _ := cl.ListPageChildren(ctx, pageID, 20)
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

	doc := godeplugin.DocumentView{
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
	}
	cl.documents.put(doc)
	return doc, nil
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
