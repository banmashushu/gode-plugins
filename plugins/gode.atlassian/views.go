package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (p *AtlassianPlugin) QueryView(ctx context.Context, params godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	tabs := []godeplugin.ViewTab{
		{ID: "jira", Label: "Jira"},
		{ID: "confluence", Label: "Confluence"},
		{ID: "workload", Label: "工时"},
	}
	activeTab := params.Tab
	if activeTab != "confluence" && activeTab != "workload" {
		activeTab = "jira"
	}

	cl, defaultJQL, spaceKey := p.getClient()
	if cl == nil || !cl.Configured() {
		return godeplugin.ViewQueryResult{
			Tabs:       tabs,
			ActiveTab:  activeTab,
			StatusText: "未登录",
			EmptyState: &godeplugin.EmptyState{
				Title:       "尚未登录 Atlassian Cloud",
				Description: "点击下方按钮通过 OAuth 2.0 浏览器一键授权（同时支持 Confluence 文档与 Jira 工单），也可点右上角齿轮切为 API Token 模式。",
				ActionID:    "atlassian.oauthLogin",
				ActionLabel: "使用 Atlassian 登录",
			},
		}, nil
	}

	if activeTab == "workload" {
		return p.queryWorkloadView(ctx, cl, tabs, params)
	}
	if activeTab == "confluence" {
		return p.queryConfluenceView(ctx, cl, spaceKey, tabs, params)
	}
	return p.queryJiraView(ctx, cl, defaultJQL, tabs, params)
}

func (p *AtlassianPlugin) queryJiraView(ctx context.Context, cl *CloudClient, defaultJQL string, tabs []godeplugin.ViewTab, params godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	filters := []godeplugin.ViewFilter{
		{ID: "my_open", Label: "指派给我"},
		{ID: "sprint", Label: "当前迭代"},
		{ID: "recent", Label: "最近更新"},
	}
	filt := params.FilterID
	if filt == "" {
		filt = "my_open"
	}

	q := strings.TrimSpace(params.Query)
	var jql string
	switch {
	case q != "" && jiraKeyExactRe.MatchString(strings.ToUpper(q)):
		jql = fmt.Sprintf("key = %s", strings.ToUpper(q))
	case q != "" && (strings.Contains(q, "=") || strings.Contains(strings.ToUpper(q), " AND ") || strings.Contains(strings.ToUpper(q), " OR ")):
		jql = q
	case q != "":
		escaped := strings.ReplaceAll(q, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		jql = fmt.Sprintf(`(summary ~ "%s" OR description ~ "%s") ORDER BY updated DESC`, escaped, escaped)
	case filt == "sprint":
		jql = "sprint in openSprints() ORDER BY updated DESC"
	case filt == "recent":
		// Atlassian Cloud /rest/api/3/search/jql requires bounded JQL queries.
		jql = "updated >= -30d ORDER BY updated DESC"
	default:
		jql = defaultJQL
	}

	issues, err := cl.SearchJira(ctx, jql, 30)
	if err != nil {
		return godeplugin.ViewQueryResult{
			Tabs:       tabs,
			ActiveTab:  "jira",
			Filters:    filters,
			ActiveFilt: filt,
			EmptyState: &godeplugin.EmptyState{
				Title:       "拉取 Jira 工单失败",
				Description: err.Error(),
				ActionID:    "open_settings",
				ActionLabel: "检查连接配置",
			},
		}, nil
	}

	items := make([]godeplugin.ViewItem, 0, len(issues))
	for _, iss := range issues {
		subParts := []string{}
		if iss.Fields.IssueType.Name != "" {
			subParts = append(subParts, iss.Fields.IssueType.Name)
		}
		if iss.Fields.Priority != nil && iss.Fields.Priority.Name != "" {
			subParts = append(subParts, iss.Fields.Priority.Name)
		}
		if iss.Fields.Assignee != nil && iss.Fields.Assignee.DisplayName != "" {
			subParts = append(subParts, iss.Fields.Assignee.DisplayName)
		}
		uri := "gode-plugin://" + pluginID + "/jira/" + iss.Key
		items = append(items, godeplugin.ViewItem{
			ID:          "jira:" + iss.Key,
			Title:       iss.Key + " " + iss.Fields.Summary,
			Subtitle:    strings.Join(subParts, " · "),
			Badge:       iss.Fields.Status.Name,
			BadgeTone:   statusTone(iss.Fields.Status.StatusCategory.Key),
			Icon:        "issue",
			DocumentURI: uri,
			ContextActions: []godeplugin.ContextAction{
				{ID: "run_task", Label: "一键执行任务...", Icon: "play", Payload: iss.Key},
				{ID: "send_to_ai", Label: "发送到 AI 对话", Icon: "chat", Payload: iss.Key},
				{ID: "copy_branch", Label: "复制建议分支名", Payload: iss.Key + "|" + iss.Fields.Summary},
				{ID: "open_browser", Label: "在浏览器中打开", Payload: cl.SiteURL + "/browse/" + iss.Key},
			},
		})
	}
	res := godeplugin.ViewQueryResult{
		Tabs:       tabs,
		ActiveTab:  "jira",
		Filters:    filters,
		ActiveFilt: filt,
		Items:      items,
		StatusText: fmt.Sprintf("Jira (%d)", len(items)),
	}
	if len(items) == 0 {
		res.EmptyState = &godeplugin.EmptyState{
			Title:       "没有匹配的 Jira 工单",
			Description: "可调整搜索关键词、输入工单号（如 PROJ-123）或切换筛选条件。",
		}
	}
	return res, nil
}

func (p *AtlassianPlugin) queryConfluenceView(ctx context.Context, cl *CloudClient, spaceKey string, tabs []godeplugin.ViewTab, params godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	filters := []godeplugin.ViewFilter{
		{ID: "spaces", Label: "空间目录"},
		{ID: "recent", Label: "最近文档"},
	}
	filt := params.FilterID
	if filt == "" {
		filt = "spaces"
	}

	// Expanding a Space or Page tree node.
	if parent := strings.TrimSpace(params.ParentID); parent != "" {
		var pages []ConfluencePage
		var err error
		if strings.HasPrefix(parent, "space:") {
			pages, err = cl.ListSpaceRootPages(ctx, strings.TrimPrefix(parent, "space:"), 40)
		} else if strings.HasPrefix(parent, "page:") {
			pages, err = cl.ListPageChildren(ctx, strings.TrimPrefix(parent, "page:"), 40)
		}
		if err != nil {
			return godeplugin.ViewQueryResult{}, err
		}
		return godeplugin.ViewQueryResult{
			Tabs:       tabs,
			ActiveTab:  "confluence",
			Filters:    filters,
			ActiveFilt: filt,
			Items:      confluencePagesToItems(cl, pages),
		}, nil
	}

	q := strings.TrimSpace(params.Query)
	if q != "" || filt == "recent" {
		pages, err := cl.SearchConfluence(ctx, q, spaceKey, 25)
		if err != nil {
			return godeplugin.ViewQueryResult{
				Tabs:       tabs,
				ActiveTab:  "confluence",
				Filters:    filters,
				ActiveFilt: filt,
				EmptyState: &godeplugin.EmptyState{
					Title:       "搜索 Confluence 文档失败",
					Description: err.Error(),
				},
			}, nil
		}
		items := confluencePagesToItems(cl, pages)
		res := godeplugin.ViewQueryResult{
			Tabs:       tabs,
			ActiveTab:  "confluence",
			Filters:    filters,
			ActiveFilt: filt,
			Items:      items,
			StatusText: fmt.Sprintf("Confluence (%d)", len(items)),
		}
		if len(items) == 0 {
			res.EmptyState = &godeplugin.EmptyState{
				Title:       "未找到匹配的 Confluence 文档",
				Description: "尝试更换关键词，或切换到「空间目录」浏览。",
			}
		}
		return res, nil
	}

	// Default: list spaces.
	spaces, err := cl.ListConfluenceSpaces(ctx, 40)
	if err != nil {
		return godeplugin.ViewQueryResult{
			Tabs:       tabs,
			ActiveTab:  "confluence",
			Filters:    filters,
			ActiveFilt: filt,
			EmptyState: &godeplugin.EmptyState{
				Title:       "拉取 Confluence 空间失败",
				Description: err.Error(),
				ActionID:    "open_settings",
				ActionLabel: "检查连接配置",
			},
		}, nil
	}
	items := make([]godeplugin.ViewItem, 0, len(spaces))
	for _, sp := range spaces {
		if spaceKey != "" && !strings.EqualFold(sp.Key, spaceKey) {
			continue
		}
		items = append(items, godeplugin.ViewItem{
			ID:          "space:" + sp.ID,
			Title:       sp.Name,
			Subtitle:    sp.Key,
			Badge:       sp.Key,
			Icon:        "folder",
			HasChildren: true,
		})
	}
	return godeplugin.ViewQueryResult{
		Tabs:       tabs,
		ActiveTab:  "confluence",
		Filters:    filters,
		ActiveFilt: filt,
		Items:      items,
		StatusText: fmt.Sprintf("Confluence (%d 空间)", len(items)),
	}, nil
}

func confluencePagesToItems(cl *CloudClient, pages []ConfluencePage) []godeplugin.ViewItem {
	items := make([]godeplugin.ViewItem, 0, len(pages))
	for _, pg := range pages {
		uri := "gode-plugin://" + pluginID + "/confluence/" + pg.ID
		webURL := cl.SiteURL + "/wiki/pages/viewpage.action?pageId=" + pg.ID
		if pg.Links.WebUI != "" {
			webURL = joinWikiURL(cl.SiteURL, pg.Links.WebUI)
		}
		items = append(items, godeplugin.ViewItem{
			ID:          "page:" + pg.ID,
			Title:       pg.Title,
			Subtitle:    "Page #" + pg.ID,
			Icon:        "doc",
			HasChildren: true,
			DocumentURI: uri,
			ContextActions: []godeplugin.ContextAction{
				{ID: "send_doc_to_ai", Label: "将文档发送到 AI 对话", Icon: "chat", Payload: pg.ID},
				{ID: "open_browser", Label: "在浏览器中打开", Payload: webURL},
			},
		})
	}
	return items
}

func statusTone(categoryKey string) string {
	switch strings.ToLower(categoryKey) {
	case "done":
		return "ok"
	case "indeterminate":
		return "accent"
	default:
		return ""
	}
}
