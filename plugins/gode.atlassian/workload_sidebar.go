package main

import (
	"cmp"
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
	result.StatusText = fmt.Sprintf("Jira · %d 个排期任务 · %d 待补全", len(w.Tasks), len(w.Pending))
	query := strings.ToLower(strings.TrimSpace(params.Query))
	result.Items = w.sidebarItems(cl.SiteURL, query, params.ParentID)
	if len(result.Items) == 0 && query != "" {
		result.EmptyState = &godeplugin.EmptyState{Title: "没有匹配的任务", Description: "试试工单号、标题或其他时间范围。"}
	}
	return result, nil
}

func workloadShortEstimate(detail string) string {
	// detail looks like "原始预估 4h · 工单累计 1h" or "原始预估待补全"
	est, _, _ := strings.Cut(strings.TrimSpace(detail), " · ")
	est = strings.TrimPrefix(est, "原始")
	return strings.TrimSpace(est)
}

func workloadPendingBadge(reason string) string {
	r := strings.TrimSpace(reason)
	switch {
	case strings.Contains(r, "开始日期") && strings.Contains(r, "截止日期"):
		return "缺起止日期"
	case strings.Contains(r, "开始日期"):
		return "缺开始日期"
	case strings.Contains(r, "截止日期") && strings.Contains(r, "早于"):
		return "日期异常"
	case strings.Contains(r, "截止日期"):
		return "缺截止日期"
	case strings.Contains(r, "原始预估"):
		return "缺原始预估"
	default:
		return "待补全"
	}
}

func (w *workload) sidebarItems(siteURL, query, parent string) []godeplugin.ViewItem {
	pendingID := "workload:pending:" + w.Period
	makeTaskCard := func(task godeplugin.ScheduleTask) godeplugin.ViewItem {
		sub := task.ID
		if task.Status != "" {
			sub += " · " + task.Status
		}
		hoursBadge := workloadPlanned(task.Hours, task.Incomplete)
		return godeplugin.ViewItem{
			ID:          "workload:" + task.ID,
			Icon:        "clock",
			Title:       task.Title,
			Subtitle:    sub,
			DocumentURI: task.DocumentURI,
			Badge:       hoursBadge,
			BadgeTone:   task.Tone,
			Card: &godeplugin.ViewCard{
				Key:          task.ID,
				Priority:     cmp.Or(task.Status, "已排期"),
				PriorityTone: task.Tone,
				Remaining:    workloadShortEstimate(task.Detail),
			},
			ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台登记工时", Payload: task.ID + "|worklog"},
			ContextActions: []godeplugin.ContextAction{
				{ID: "open_legacy_issue", Label: "在新标签页打开旧版详情", Payload: task.ID},
				{ID: "open_browser", Label: "在浏览器中打开", Payload: siteURL + "/browse/" + task.ID},
			},
		}
	}
	makePendingCard := func(item godeplugin.LinkedItem) godeplugin.ViewItem {
		sub := item.ID
		if item.Subtitle != "" {
			sub += " · " + item.Subtitle
		}
		return godeplugin.ViewItem{
			ID:          "workload:" + item.ID,
			Icon:        "status",
			Title:       item.Title,
			Subtitle:    sub,
			DocumentURI: item.DocumentURI,
			Badge:       workloadPendingBadge(item.Subtitle),
			BadgeTone:   "warn",
			Card: &godeplugin.ViewCard{
				Key:          item.ID,
				Priority:     "点此去工作台补齐",
				PriorityTone: "warn",
				Remaining:    truncateRunes(item.Subtitle, 24),
			},
			ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台补全", Payload: item.ID + "|worklog"},
			ContextActions: []godeplugin.ContextAction{
				{ID: "open_legacy_issue", Label: "在新标签页打开旧版详情", Payload: item.ID},
				{ID: "open_browser", Label: "在浏览器中打开", Payload: siteURL + "/browse/" + item.ID},
			},
		}
	}

	// Legacy ParentID lazy expansion for pending group.
	if parent == pendingID {
		out := make([]godeplugin.ViewItem, 0, len(w.Pending))
		for _, item := range w.Pending {
			out = append(out, makePendingCard(item))
		}
		return out
	}
	if parent != "" {
		return nil
	}

	// Local search across the entire selected period + pending items.
	if query != "" {
		var matched []godeplugin.ViewItem
		for _, item := range w.Pending {
			if strings.Contains(strings.ToLower(item.ID+" "+item.Title+" "+item.Subtitle), query) {
				matched = append(matched, makePendingCard(item))
			}
		}
		for _, task := range w.Tasks {
			if task.Incomplete {
				continue // Already included in Pending matches.
			}
			if strings.Contains(strings.ToLower(task.ID+" "+task.Title+" "+task.Status), query) {
				matched = append(matched, makeTaskCard(task))
			}
		}
		return matched
	}

	// Default prototype card + section layout:
	// 1. Top Plan Overview Card (click -> workload_panel)
	// 2. Section: 今日排期任务 (expanded, ViewCard per task -> Jira Workspace worklog tab)
	// 3. Section: 待补全日期 / 预估 (collapsible, ViewCard per pending issue -> Jira Workspace)
	todayCards := make([]godeplugin.ViewItem, 0, len(w.todayTasks))
	for _, task := range w.todayTasks {
		todayCards = append(todayCards, makeTaskCard(task))
	}
	rank := map[string]int{"accent": -1, "ok": 1}
	sort.SliceStable(todayCards, func(i, j int) bool { return rank[todayCards[i].BadgeTone] < rank[todayCards[j].BadgeTone] })

	summary := w.summary()
	anchorDate := w.anchor.Format(time.DateOnly)
	todaySubtitle := "今日休息"
	todayTone := ""
	for _, d := range w.Days {
		if d.Date == w.Today {
			todaySubtitle = "今日 " + workloadPlanned(d.Planned, d.Incomplete) + " / " + workloadHours(d.Capacity)
			if excess := workloadExcess(d); excess > 0 {
				todaySubtitle += " · 超出 " + workloadPlanned(excess, d.Incomplete)
				todayTone = "error"
			}
			break
		}
	}
	overloadText := ""
	if summary.overload.Tone == "error" {
		overloadText = "超载 " + summary.overload.Value
	}
	planKey := summary.plan.Label + " · 查看排期看板"
	header := godeplugin.ViewItem{
		ID:          "workload:" + w.Period,
		Icon:        "calendar",
		Title:       fmt.Sprintf("已排期 %s / %s · 点击右侧展开排期总览", summary.plan.Value, summary.capacity.Value),
		Subtitle:    summary.plan.Value + " / " + summary.capacity.Value,
		Badge:       summary.balance.Label + " " + summary.balance.Value,
		BadgeTone:   summary.balance.Tone,
		DocumentURI: workloadURI(w.Period, w.anchor),
		Card: &godeplugin.ViewCard{
			Key:          planKey,
			Priority:     todaySubtitle,
			PriorityTone: todayTone,
			Remaining:    overloadText,
		},
		ClickAction: &godeplugin.ActionButton{ID: "open_workload_panel", Label: "打开我的工时与排期", Payload: w.Period + "|" + anchorDate},
	}

	items := []godeplugin.ViewItem{
		header,
		{
			ID:       "workload:today:" + w.Period,
			Icon:     "clock",
			Title:    "今日排期任务",
			Subtitle: "今日暂无已排期任务，点击上方计划卡片查看排期看板",
			Section: &godeplugin.ViewSection{
				Items: todayCards,
			},
		},
	}

	if len(w.Pending) > 0 {
		pendingCards := make([]godeplugin.ViewItem, 0, len(w.Pending))
		for _, item := range w.Pending {
			pendingCards = append(pendingCards, makePendingCard(item))
		}
		items = append(items, godeplugin.ViewItem{
			ID:        pendingID,
			Icon:      "folder",
			Title:     "待补全日期 / 预估",
			Badge:     strconv.Itoa(len(w.Pending)),
			BadgeTone: "warn",
			Section: &godeplugin.ViewSection{
				Items:     pendingCards,
				Preview:   3,
				Collapsed: len(pendingCards) > 3,
			},
		})
	}
	return items
}
