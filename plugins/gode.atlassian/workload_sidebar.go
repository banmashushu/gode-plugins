package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (p *AtlassianPlugin) queryWorkloadView(ctx context.Context, cl *CloudClient, tabs []godeplugin.ViewTab, params godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	period := params.FilterID
	if period != "day" && period != "month" {
		period = "week"
	}
	result := godeplugin.ViewQueryResult{
		SearchPlaceholder: "搜索我的任务", Tabs: tabs, ActiveTab: "workload", ActiveFilt: period,
		Filters: []godeplugin.ViewFilter{{ID: "day", Label: "今天"}, {ID: "week", Label: "本周"}, {ID: "month", Label: "本月"}},
	}
	w, err := p.loadWorkload(ctx, cl, period, time.Now().Format(time.DateOnly))
	if err != nil {
		if params.ParentID != "" {
			return result, err
		}
		result.EmptyState = &godeplugin.EmptyState{
			Title: "无法加载我的工时", Description: err.Error(), ActionID: "open_settings", ActionLabel: "检查配置",
		}
		return result, nil
	}
	cl.jiraCache.putWorkload(w.Period, w.anchor.Format(time.DateOnly), w, time.Now())
	result.StatusText = fmt.Sprintf("Jira · %d 个任务 · %d 待补全", len(w.Tasks), len(w.Pending))
	query := strings.ToLower(strings.TrimSpace(params.Query))
	result.Items = w.sidebarItems(cl.SiteURL, query, params.ParentID)
	if len(result.Items) == 0 && query != "" {
		result.EmptyState = &godeplugin.EmptyState{Title: "没有匹配的任务", Description: "试试工单号、标题或其他时间范围。"}
	}
	return result, nil
}

func (w *workload) sidebarItems(siteURL, query, parent string) []godeplugin.ViewItem {
	pendingID := "workload:pending:" + w.Period
	var items []godeplugin.ViewItem
	add := func(key, title, uri, subtitle, badge, tone string) {
		if query != "" && !strings.Contains(strings.ToLower(key+" "+title+" "+subtitle), query) {
			return
		}
		if subtitle != "" {
			subtitle = " · " + subtitle
		}
		items = append(items, godeplugin.ViewItem{
			ID: "workload:" + key, Icon: "status", Title: title, Subtitle: key + subtitle,
			DocumentURI: uri, Badge: badge, BadgeTone: tone,
			ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台登记工时", Payload: key + "|worklog"},
			ContextActions: []godeplugin.ContextAction{
				{ID: "open_legacy_issue", Label: "在新标签页打开旧版详情", Payload: key},
				{ID: "open_browser", Label: "在浏览器中打开", Payload: siteURL + "/browse/" + key},
			},
		})
	}
	if parent == pendingID || query != "" {
		for _, item := range w.Pending {
			add(item.ID, item.Title, item.DocumentURI, item.Subtitle, "待补全", "warn")
		}
	}
	if parent != "" {
		return items
	}
	// Search the full selected period locally. In the default list, only
	// show today's share of each task, including any multi-day work.
	tasks := w.todayTasks
	if query != "" {
		tasks = w.Tasks
	}
	for _, task := range tasks {
		if query != "" && task.Incomplete {
			continue // Already shown among pending matches.
		}
		add(task.ID, task.Title, task.DocumentURI, task.Status, workloadPlanned(task.Hours, task.Incomplete), task.Tone)
	}
	if query != "" {
		return items
	}
	rank := map[string]int{"accent": -1, "ok": 1}
	sort.SliceStable(items, func(i, j int) bool { return rank[items[i].BadgeTone] < rank[items[j].BadgeTone] })
	summary := w.summary()
	anchorDate := w.anchor.Format(time.DateOnly)
	header := godeplugin.ViewItem{
		ID: "workload:" + w.Period, Icon: "calendar", Title: summary.plan.Label + " · 查看排期",
		Subtitle: summary.plan.Value + " / " + summary.capacity.Value, Badge: summary.balance.Label + " " + summary.balance.Value,
		BadgeTone: summary.balance.Tone, DocumentURI: workloadURI(w.Period, w.anchor),
		ClickAction: &godeplugin.ActionButton{ID: "open_workload_panel", Label: "打开我的工时与排期", Payload: w.Period + "|" + anchorDate},
	}
	count := fmt.Sprintf("今日任务  %d", len(items))
	if w.Period == "day" {
		header.Title = count
	} else {
		today := godeplugin.ViewItem{
			ID: "workload:day", Icon: "clock", Title: count, DocumentURI: workloadURI("day", w.anchor), Subtitle: "休息日",
			ClickAction: &godeplugin.ActionButton{ID: "open_workload_panel", Label: "查看今日排期", Payload: "day|" + anchorDate},
		}
		for _, d := range w.Days {
			if d.Date == w.Today {
				today.Subtitle = workloadPlanned(d.Planned, d.Incomplete) + " / " + workloadHours(d.Capacity)
				if excess := workloadExcess(d); excess > 0 {
					today.Badge = "超出 " + workloadPlanned(excess, d.Incomplete)
					today.BadgeTone = "error"
				}
				break
			}
		}
		items = append([]godeplugin.ViewItem{today}, items...)
	}
	items = append([]godeplugin.ViewItem{header}, items...)
	if len(w.Pending) > 0 {
		items = append(items, godeplugin.ViewItem{ID: pendingID, Title: "待补全", Icon: "folder", Badge: strconv.Itoa(len(w.Pending)), BadgeTone: "warn", HasChildren: true})
	}
	return items
}
