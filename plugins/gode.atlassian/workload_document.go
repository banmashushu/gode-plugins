package main

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (p *AtlassianPlugin) openWorkloadDocument(ctx context.Context, cl *CloudClient, period, date string) (godeplugin.DocumentView, error) {
	w, err := p.loadWorkload(ctx, cl, period, date)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}
	summary := w.summary()
	return godeplugin.DocumentView{
		URI: workloadURI(period, w.anchor), TabTitle: "我的工时", Title: "我的工时与任务", KindBadge: "Jira",
		Schedule: &w.ScheduleView, Actions: w.actions(), MarkdownBody: w.markdown(),
		Meta: []godeplugin.MetaItem{summary.plan, summary.capacity, summary.balance, summary.overload},
	}, nil
}

func (w *workload) actions() []godeplugin.ActionButton {
	move := func(direction int) string {
		switch w.Period {
		case "month":
			// Use day one to avoid carrying January 31 into March.
			return workloadURI("month", w.start.AddDate(0, direction, 0))
		case "week":
			return workloadURI("week", w.anchor.AddDate(0, 0, direction*7))
		default:
			return workloadURI("day", w.anchor.AddDate(0, 0, direction))
		}
	}
	today, _ := time.Parse(time.DateOnly, w.Today)
	unit := map[string]string{"day": "天", "week": "周", "month": "月"}[w.Period]
	return []godeplugin.ActionButton{
		{ID: "workload_today", Label: "今天", Payload: workloadURI(w.Period, today)},
		{ID: "workload_prev", Label: "上一" + unit, Payload: move(-1)},
		{ID: "workload_next", Label: "下一" + unit, Payload: move(1)},
		{ID: "workload_day", Label: "日", Primary: w.Period == "day", Payload: workloadURI("day", w.anchor)},
		{ID: "workload_week", Label: "周", Primary: w.Period == "week", Payload: workloadURI("week", w.anchor)},
		{ID: "workload_month", Label: "月", Primary: w.Period == "month", Payload: workloadURI("month", w.anchor)},
		{ID: "refresh", Label: "刷新", Icon: "refresh"},
	}
}

func workloadHours(hours float64) string {
	rounded := math.Round(hours*10) / 10
	if rounded == 0 {
		return "0h"
	}
	return strconv.FormatFloat(rounded, 'f', -1, 64) + "h"
}

func workloadPlanned(hours float64, incomplete bool) string {
	if !incomplete {
		return workloadHours(hours)
	}
	if hours == 0 {
		return "待估"
	}
	return "≥" + workloadHours(hours)
}

func workloadBalance(hours float64, incomplete bool) string {
	if incomplete {
		return "≤" + workloadHours(hours)
	}
	return workloadHours(hours)
}

type workloadSummary struct {
	plan, capacity, balance, overload godeplugin.MetaItem
}

func workloadExcess(d godeplugin.ScheduleDay) float64 {
	if excess := d.Planned - d.Capacity; excess > 1e-9 {
		return excess
	}
	return 0
}

func (w *workload) summary() workloadSummary {
	var total godeplugin.ScheduleDay
	overloaded := 0
	for _, d := range w.Days {
		total.Planned += d.Planned
		total.Capacity += d.Capacity
		total.Incomplete = total.Incomplete || d.Incomplete
		if workloadExcess(d) > 0 {
			overloaded++
		}
	}
	label := map[string]string{"day": "今日计划", "week": "本周计划", "month": "本月计划"}[w.Period]
	balance := godeplugin.MetaItem{Label: "剩余", Value: workloadBalance(total.Capacity-total.Planned, total.Incomplete)}
	if excess := workloadExcess(total); excess > 0 {
		balance = godeplugin.MetaItem{Label: "超出", Value: workloadPlanned(excess, total.Incomplete), Tone: "error"}
	}
	days := godeplugin.MetaItem{Label: "超载天数", Value: fmt.Sprintf("%d天", overloaded)}
	if overloaded > 0 {
		days.Tone = "error"
	}
	if total.Incomplete {
		days.Value = "≥" + days.Value
	}
	return workloadSummary{
		plan:     godeplugin.MetaItem{Label: label, Value: workloadPlanned(total.Planned, total.Incomplete)},
		capacity: godeplugin.MetaItem{Label: "可用工时", Value: workloadHours(total.Capacity)},
		balance:  balance, overload: days,
	}
}

// Older hosts ignore Schedule, so keep daily balances and native Jira links
// available as Markdown too. Treat issue titles as plain text.
func (w *workload) markdown() string {
	var out strings.Builder
	fmt.Fprintf(&out, "## %s", w.start.Format(time.DateOnly))
	if w.Period != "day" {
		fmt.Fprintf(&out, " 至 %s", w.end.Format(time.DateOnly))
	}
	out.WriteString("\n\n| 日期 | 计划工时 | 剩余工时 | 可用工时 |\n| --- | ---: | ---: | ---: |\n")
	for _, d := range w.Days {
		fmt.Fprintf(&out, "| [%s](%s) | %s | %s | %s |\n", d.Date, d.DocumentURI,
			workloadPlanned(d.Planned, d.Incomplete), workloadBalance(d.Capacity-d.Planned, d.Incomplete), workloadHours(d.Capacity))
	}
	escape := strings.NewReplacer("\n", " ", "\r", " ", "\\", "\\\\", "[", "\\[", "]", "\\]", "*", "\\*", "_", "\\_", "<", "&lt;", ">", "&gt;", "`", "\\`")
	out.WriteString("\n## 任务排期\n\n")
	if len(w.Tasks) == 0 {
		out.WriteString("本期没有已排期的任务。\n")
	}
	for _, task := range w.Tasks {
		span := task.StartDate
		if span != task.EndDate {
			span += " 至 " + task.EndDate
		}
		fmt.Fprintf(&out, "- [%s](%s) %s · %s · 本期计划 %s %s · %s\n", task.ID, task.DocumentURI, escape.Replace(task.Title),
			span, workloadPlanned(task.Hours, task.Incomplete), escape.Replace(task.Status), task.Detail)
	}
	if len(w.Pending) > 0 {
		fmt.Fprintf(&out, "\n## 待补全（%d）\n\n", len(w.Pending))
		for _, item := range w.Pending {
			fmt.Fprintf(&out, "- [%s](%s) %s · %s\n", item.ID, item.DocumentURI, escape.Replace(item.Title), item.Subtitle)
		}
	}
	return out.String()
}
