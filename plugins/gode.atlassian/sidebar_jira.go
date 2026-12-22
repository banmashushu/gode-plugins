package main

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

var jiraViews = []godeplugin.ViewFilter{
	{ID: "my_open", Label: "我的任务"}, {ID: "sprint", Label: "当前迭代"}, {ID: "today", Label: "今日任务"},
	{ID: "week", Label: "本周任务"}, {ID: "overdue", Label: "已逾期"}, {ID: "created", Label: "我创建的"},
	{ID: "done", Label: "最近完成"}, {ID: "all", Label: "全部工单"}, {ID: "recent", Label: "最近更新"},
}

var jiraSorts = []godeplugin.ViewSort{
	{ID: "smart", Label: "智能排序", Hint: "已加载的工单按逾期、进行中、截止日期和优先级排列"},
	{ID: "updated", Label: "更新时间", Direction: "desc"}, {ID: "created", Label: "创建时间", Direction: "desc"},
	{ID: "priority", Label: "优先级", Direction: "desc"}, {ID: "end", Label: "截止日期", Direction: "asc"},
	{ID: "start", Label: "开始日期", Direction: "asc"}, {ID: "estimate", Label: "原始预估", Direction: "desc"},
	{ID: "remaining", Label: "剩余工时", Direction: "desc"}, {ID: "key", Label: "工单编号", Direction: "desc"},
}

const assignedToMe = "assignee = currentUser()"

var jqlPattern = regexp.MustCompile(`(?i)^[\s(]*(?:not\s+)?(?:[\pL\d_.-]+|cf\[\d+\]|"[^"]+"|'[^']+')\s*(?:[=~<>]|!=|!~|\b(?:not\s+)?in\s*\(|\bis\s+(?:not\s+)?(?:null|empty)\b|\b(?:was|changed)\b)`)

func explicitJQL(q string) bool {
	return strings.HasPrefix(strings.ToLower(q), "jql:") || jqlPattern.MatchString(q)
}

// Skip quoted literals (including escaped quotes) when looking for a user-specified ordering.
var jqlParts = regexp.MustCompile(`(?i)"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\border\s+by\b`)

func splitJQL(q string) (string, string) {
	for _, idx := range jqlParts.FindAllStringIndex(q, -1) {
		if q[idx[0]] != '\'' && q[idx[0]] != '"' {
			return strings.TrimSpace(q[:idx[0]]), strings.TrimSpace(q[idx[1]:])
		}
	}
	return q, ""
}

func quoteQuery(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", " ").Replace(v) + `"`
}

func quotedList(vals []string) string {
	q := make([]string, 0, len(vals))
	for _, v := range vals {
		q = append(q, quoteQuery(v))
	}
	return "(" + strings.Join(q, ", ") + ")"
}

func jiraQuickView(id, defaultJQL, start string, now time.Time) string {
	today := now.Format(time.DateOnly)
	switch id {
	case "sprint":
		return assignedToMe + " AND sprint in openSprints()"
	case "today", "week":
		first, last := now, now
		if id == "week" {
			first = now.AddDate(0, 0, -(int(now.Weekday())+6)%7)
			last = first.AddDate(0, 0, 6)
		}
		return fmt.Sprintf("%s AND %s <= %s AND duedate >= %s", assignedToMe, start, quoteQuery(last.Format(time.DateOnly)), quoteQuery(first.Format(time.DateOnly)))
	case "overdue":
		return assignedToMe + " AND statusCategory != Done AND duedate < " + quoteQuery(today)
	case "created":
		return "creator = currentUser()"
	case "done":
		return assignedToMe + " AND statusCategory = Done AND statusCategoryChangedDate >= -7d"
	case "recent":
		return "updated >= -30d"
	case "all":
		return `created >= "1970-01-01"`
	default:
		return defaultJQL
	}
}

func deadlineClause(v string, now time.Time) (string, error) {
	today := now.Format(time.DateOnly)
	switch v {
	case "late":
		return "duedate < " + quoteQuery(today) + " AND statusCategory != Done", nil
	case "today":
		return "duedate = " + quoteQuery(today), nil
	case "week", "next":
		first := now.AddDate(0, 0, -(int(now.Weekday())+6)%7)
		if v == "next" {
			first = first.AddDate(0, 0, 7)
		}
		v = first.Format(time.DateOnly) + ".." + first.AddDate(0, 0, 6).Format(time.DateOnly)
	}
	a, b, ok := strings.Cut(v, "..")
	if !ok || a == "" && b == "" || a != "" && b != "" && a > b {
		return "", fmt.Errorf("无效的截止日期范围")
	}
	var parts []string
	for i, date := range []string{a, b} {
		if date == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return "", fmt.Errorf("请使用 YYYY-MM-DD 日期")
		}
		parts = append(parts, []string{"duedate >= ", "duedate <= "}[i]+quoteQuery(date))
	}
	return strings.Join(parts, " AND "), nil
}

func jiraClause(field string, values []string, now time.Time) (string, error) {
	var alternatives, terms []string
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			continue
		}
		switch {
		case field == "due":
			part, err := deadlineClause(v, now)
			if err != nil {
				return "", err
			}
			alternatives = append(alternatives, "("+part+")")
		case field == "issuetype" && (v == "子任务" || v == "子任務"):
			// A saved view can be applied before the first unfiltered page.
			alternatives = append(alternatives, "issuetype in subTaskIssueTypes()")
		case field == "assignee" && v == "$me":
			alternatives = append(alternatives, assignedToMe)
		case field == "assignee" && v == "$empty":
			alternatives = append(alternatives, "assignee is EMPTY")
		default:
			terms = append(terms, v)
		}
	}
	if len(terms) > 0 {
		alternatives = append(alternatives, field+" in "+quotedList(terms))
	}
	if len(alternatives) == 0 {
		return "", nil
	}
	return "(" + strings.Join(alternatives, " OR ") + ")", nil
}

// A key or a complete JQL query can cross the current quick view. Typed
// keywords refine it. In either case the explicitly chosen facets still apply.
func sidebarJQL(req godeplugin.ViewQueryParams, defaultJQL, start string, now time.Time) (query, hint string, smart bool, err error) {
	opt := req.Options
	raw := jiraQuickView(req.FilterID, defaultJQL, start, now)
	if raw == defaultJiraJQL {
		raw, _ = splitJQL(raw)
	}
	q := strings.TrimSpace(req.Query)
	var keyword string
	switch {
	case q == "":
	case jiraKeyExactRe.MatchString(strings.ToUpper(q)):
		raw = "key = " + strings.ToUpper(q)
		hint = "按工单号查找 · 全部工单"
	case explicitJQL(q):
		raw = q
		if strings.HasPrefix(strings.ToLower(q), "jql:") {
			raw = strings.TrimSpace(q[4:])
		}
		hint = "JQL · 全部工单"
	default:
		keyword = "(summary ~ " + quoteQuery(q) + " OR description ~ " + quoteQuery(q) + ")"
	}
	base, order := splitJQL(raw)
	if base == "" {
		return "", hint, false, fmt.Errorf("请输入有效的查询条件")
	}
	clauses := []string{"(" + base + ")"}
	if keyword != "" {
		clauses = append(clauses, keyword)
	}
	for _, field := range []string{"status", "issuetype", "priority", "project", "assignee", "due"} {
		part, e := jiraClause(field, opt.Facets[field], now)
		if e != nil {
			return "", hint, false, e
		}
		if part != "" {
			clauses = append(clauses, part)
		}
	}
	if opt.Sort != "" || order == "" {
		fields := map[string]string{"updated": "updated", "created": "created", "priority": "priority", "end": "duedate", "start": start, "estimate": "originalEstimate", "remaining": "remainingEstimate", "key": "key"}
		switch opt.Sort {
		case "", "smart":
			smart = true
			order = "duedate ASC, priority DESC, updated DESC, key ASC"
		default:
			name := fields[opt.Sort]
			if name == "" {
				return "", hint, false, fmt.Errorf("未知的排序项")
			}
			dir := strings.ToUpper(opt.Direction)
			if dir == "" {
				for _, s := range jiraSorts {
					if s.ID == opt.Sort {
						dir = strings.ToUpper(s.Direction)
					}
				}
			}
			if dir != "ASC" && dir != "DESC" {
				return "", hint, false, fmt.Errorf("无效的排序方向")
			}
			order = name + " " + dir
			if name != "key" {
				order += ", key ASC"
			}
		}
	} else {
		hint = strings.TrimSpace(hint + " · 使用 JQL 排序")
		hint = strings.TrimPrefix(hint, "· ")
	}
	return strings.Join(clauses, " AND ") + " ORDER BY " + order, hint, smart, nil
}

func jiraItem(cl *CloudClient, iss JiraIssue) godeplugin.ViewItem {
	f := iss.Fields
	var parts []string
	if f.IssueType.Name != "" {
		parts = append(parts, f.IssueType.Name)
	}
	if f.Priority != nil && f.Priority.Name != "" {
		parts = append(parts, f.Priority.Name)
	}
	if f.Assignee != nil && f.Assignee.DisplayName != "" {
		parts = append(parts, f.Assignee.DisplayName)
	}
	return godeplugin.ViewItem{
		ID: "jira:" + iss.Key, Title: iss.Key + " " + f.Summary, Subtitle: strings.Join(parts, " · "), Badge: f.Status.Name,
		BadgeTone: statusTone(f.Status.StatusCategory.Key), Icon: "issue", DocumentURI: pluginRoot + "jira/" + iss.Key,
		ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台打开", Payload: iss.Key},
		ContextActions: []godeplugin.ContextAction{
			{ID: "open_legacy_issue", Label: "在新标签页打开旧版详情", Payload: iss.Key},
			{ID: "run_task", Label: "一键执行任务...", Icon: "play", Payload: iss.Key},
			{ID: "send_to_ai", Label: "发送到 AI 对话", Icon: "chat", Payload: iss.Key},
			{ID: "copy_branch", Label: "复制建议分支名", Payload: iss.Key + "|" + f.Summary},
			{ID: "open_browser", Label: "在浏览器中打开", Payload: cl.SiteURL + "/browse/" + iss.Key},
		},
	}
}

func countDoneSubtasks(subs []JiraSubtask) int {
	done := 0
	for _, st := range subs {
		if isJiraStatusDone(st.Fields.Status) {
			done++
		}
	}
	return done
}

func jiraChildTreeItem(cl *CloudClient, iss JiraIssue, now time.Time) godeplugin.ViewItem {
	item := jiraItem(cl, iss)
	f := iss.Fields
	item.Icon = "status"
	var parts []string
	if f.Assignee != nil && strings.TrimSpace(f.Assignee.DisplayName) != "" {
		parts = append(parts, strings.TrimSpace(f.Assignee.DisplayName))
	}
	done := isJiraStatusDone(f.Status)
	if !done {
		if left := jiraTimeDuration(f.TimeTracking.RemainingEstimate, cmp.Or(f.TimeTracking.RemainingEstimateSeconds, f.TimeEstimate)); left != "" {
			parts = append(parts, "余 "+left)
		}
	}
	if date, e := time.Parse(time.DateOnly, f.DueDate); e == nil {
		today, _ := time.Parse(time.DateOnly, now.Format(time.DateOnly))
		days := int(date.Sub(today).Hours() / 24)
		switch {
		case !done && days < 0:
			parts = append(parts, fmt.Sprintf("逾期 %d 天", -days))
		case !done && days == 0:
			parts = append(parts, "今天截止")
		case !done && days == 1:
			parts = append(parts, "明天截止")
		default:
			parts = append(parts, date.Format("01/02")+" 截止")
		}
	}
	if total := len(f.Subtasks); total > 0 {
		item.HasChildren = true
		parts = append(parts, fmt.Sprintf("子任务 %d/%d", countDoneSubtasks(f.Subtasks), total))
	} else if isEpicIssueType(f.IssueType) {
		item.HasChildren = true
	}
	if len(parts) > 0 {
		item.Subtitle = strings.Join(parts, " · ")
	}
	return item
}

func issueCard(cl *CloudClient, iss JiraIssue, now time.Time, smart bool) godeplugin.ViewItem {
	item := jiraItem(cl, iss)
	f := iss.Fields
	info := &godeplugin.ViewCard{Key: iss.Key}
	if cl != nil {
		if _, fresh := cl.jiraCache.getDetail(iss.Key, now); fresh != cacheMiss {
			info.Key = iss.Key + " ●"
			item.Title = info.Key + " " + iss.Fields.Summary
		}
	}
	item.Card = info
	if f.Priority != nil {
		info.Priority = f.Priority.Name
		switch strings.ToLower(info.Priority) {
		case "highest", "p0", "critical", "blocker":
			info.PriorityTone = "error"
		case "high", "p1":
			info.PriorityTone = "warn"
		case "medium", "p2":
			info.PriorityTone = "accent"
		}
	}
	if kind := strings.ToLower(f.IssueType.Name); strings.Contains(kind, "bug") || strings.Contains(kind, "缺陷") {
		item.Icon = "bug"
	}
	done := isJiraStatusDone(f.Status)
	rank := 2
	if done {
		rank = 3
	} else if f.Status.StatusCategory.Key == "indeterminate" {
		rank = 1
	}
	if !done {
		if left := jiraTimeDuration(f.TimeTracking.RemainingEstimate, cmp.Or(f.TimeTracking.RemainingEstimateSeconds, f.TimeEstimate)); left != "" {
			info.Remaining = "余 " + left
		}
	}
	if total := len(f.Subtasks); total > 0 {
		subDone := countDoneSubtasks(f.Subtasks)
		item.HasChildren = true
		subLabel := fmt.Sprintf("子任务 %d/%d", subDone, total)
		if item.Subtitle != "" {
			item.Subtitle += " · " + subLabel
		} else {
			item.Subtitle = subLabel
		}
		if info.Remaining != "" {
			info.Remaining += fmt.Sprintf(" · %d/%d", subDone, total)
		} else {
			info.Remaining = subLabel
		}
	} else if isEpicIssueType(f.IssueType) {
		item.HasChildren = true
	}
	if date, e := time.Parse(time.DateOnly, f.DueDate); e == nil {
		today, _ := time.Parse(time.DateOnly, now.Format(time.DateOnly))
		days := int(date.Sub(today).Hours() / 24)
		switch {
		case !done && days < 0:
			rank = 0
			info.Deadline = fmt.Sprintf("逾期 %d 天", -days)
			info.DeadlineTone = "error"
		case !done && days == 0:
			info.Deadline = "今天截止"
			info.DeadlineTone = "error"
		case !done && days == 1:
			info.Deadline = "明天截止"
			info.DeadlineTone = "warn"
		default:
			info.Deadline = date.Format("01/02") + " 截止"
		}
	}
	if smart {
		item.Rank = rank
	}
	return item
}

func (p *AtlassianPlugin) jiraSidebarChildren(ctx context.Context, cl *CloudClient, tabs []godeplugin.ViewTab, req godeplugin.ViewQueryParams, parentID string) (godeplugin.ViewQueryResult, error) {
	res := godeplugin.ViewQueryResult{ActiveTab: "jira", ActiveFilt: req.FilterID, Tabs: tabs, Filters: jiraViews, CacheSeconds: 60}
	parentKey := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(parentID, "jira:")))
	if !jiraKeyExactRe.MatchString(parentKey) {
		return res, fmt.Errorf("无效的父工单号 %q", parentID)
	}
	page, err := cl.SearchJiraChildren(ctx, parentKey, req.Cursor, 30)
	if err != nil {
		return res, err
	}
	if page.IsLast == nil || !*page.IsLast {
		if page.NextPageToken == req.Cursor && req.Cursor != "" || page.IsLast != nil && page.NextPageToken == "" {
			return res, fmt.Errorf("Jira 分页标记无效，请刷新重试")
		}
		res.NextCursor = page.NextPageToken
	}
	now := time.Now()
	cl.jiraCache.putRawSummaries(page.Issues, now)
	for _, iss := range page.Issues {
		if iss.Key != "" {
			res.Items = append(res.Items, jiraChildTreeItem(cl, iss, now))
		}
	}
	return res, nil
}

func (p *AtlassianPlugin) jiraSidebar(ctx context.Context, cl *CloudClient, defaultJQL string, tabs []godeplugin.ViewTab, req godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	p.mu.RLock()
	start := cmp.Or(p.workloadConfig.startField, "10015")
	p.mu.RUnlock()
	now := time.Now()
	if !slices.ContainsFunc(jiraViews, func(v godeplugin.ViewFilter) bool { return v.ID == req.FilterID }) {
		req.FilterID = "my_open"
	}
	if parentID := strings.TrimSpace(req.ParentID); parentID != "" {
		return p.jiraSidebarChildren(ctx, cl, tabs, req, parentID)
	}
	res := godeplugin.ViewQueryResult{ActiveTab: "jira", ActiveFilt: req.FilterID, Tabs: tabs, Filters: jiraViews, SearchPlaceholder: "搜索工单号、标题或 JQL", CacheSeconds: 60}
	req.Options = cl.sidebar.jiraOptions(req.Options)
	jql, hint, smart, err := sidebarJQL(req, defaultJQL, "cf["+start+"]", now)
	var page JiraSearchPage
	if err == nil {
		payload := map[string]any{"jql": jql, "maxResults": 30, "fields": []string{"summary", "status", "priority", "issuetype", "assignee", "updated", "duedate", "timeestimate", "subtasks"}}
		if req.Cursor != "" {
			payload["nextPageToken"] = req.Cursor
		}
		err = cl.doJSON(ctx, http.MethodPost, "/rest/api/3/search/jql", payload, &page)
	}
	res.Controls = cl.sidebar.jiraControls(page.Issues)
	if err == nil {
		cl.jiraCache.putRawSummaries(page.Issues, now)
		if req.Cursor == "" && len(req.Options.Facets) == 0 && (req.Options.Sort == "" || req.Options.Sort == "smart") {
			cl.jiraCache.putRawList(req.FilterID, req.Query, page.Issues, smart, now)
		}
	}
	if err == nil && req.FilterID == "my_open" && req.Query == "" && len(req.Options.Facets) == 0 && req.Cursor == "" {
		cl.sidebar.mu.Lock()
		cl.sidebar.myKeys = nil
		for _, issue := range page.Issues {
			if jiraKeyExactRe.MatchString(issue.Key) {
				cl.sidebar.myKeys = append(cl.sidebar.myKeys, issue.Key)
			}
		}
		cl.sidebar.mu.Unlock()
	}
	res.Controls.ScopeHint = hint
	term := strings.TrimSpace(req.Query)
	res.Controls.QueryOverridesFilter = explicitJQL(term) || jiraKeyExactRe.MatchString(strings.ToUpper(term))
	if !smart && req.Options.Sort == "" && err == nil {
		res.Controls.Sorts = append([]godeplugin.ViewSort{{ID: "", Label: "JQL 排序"}}, jiraSorts...)
	}
	if err != nil {
		res.Problem = err.Error()
		res.EmptyState = &godeplugin.EmptyState{Title: "无法查询工单", Description: err.Error()}
		return res, nil
	}
	if page.IsLast == nil || !*page.IsLast {
		if page.NextPageToken == req.Cursor && req.Cursor != "" || page.IsLast != nil && page.NextPageToken == "" {
			return res, fmt.Errorf("Jira 分页标记无效，请刷新重试")
		}
		res.NextCursor = page.NextPageToken
	}
	for _, iss := range page.Issues {
		if iss.Key != "" {
			res.Items = append(res.Items, issueCard(cl, iss, now, smart))
		}
	}
	slices.SortStableFunc(res.Items, func(a, b godeplugin.ViewItem) int { return cmp.Compare(a.Rank, b.Rank) })
	res.StatusText = fmt.Sprintf("Jira (%d)", len(res.Items))
	if len(res.Items) == 0 {
		res.EmptyState = &godeplugin.EmptyState{Title: "没有匹配的工单", Description: "试试其他视图、搜索词或筛选条件。"}
	}
	return res, nil
}
