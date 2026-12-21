package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type workloadConfig struct {
	startField string
	hours      float64
	calendar   map[time.Time]float64
	allIssues  bool
	err        error
}

func parseWorkloadConfig(cfg map[string]string) workloadConfig {
	c := workloadConfig{startField: "10015", hours: 8, allIssues: cfg["workloadIssueTypes"] == "all"}
	if raw := strings.TrimSpace(cfg["workloadStartField"]); raw != "" {
		id, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || id == 0 {
			return workloadConfig{err: fmt.Errorf("开始日期字段应为数字 ID，例如 10015")}
		}
		c.startField = strconv.FormatUint(id, 10)
	}
	if raw := strings.TrimSpace(cfg["workloadHoursPerDay"]); raw != "" {
		h, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(h > 0 && h <= 24) {
			return workloadConfig{err: fmt.Errorf("每天可用工时应大于 0 且不超过 24 小时")}
		}
		c.hours = h
	}
	c.calendar = make(map[time.Time]float64)
	for _, entry := range strings.FieldsFunc(cfg["workloadCalendar"], func(r rune) bool { return r == ',' || r == '\n' }) {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		date, value, _ := strings.Cut(entry, "=")
		d, dateErr := time.Parse(time.DateOnly, strings.TrimSpace(date))
		h, hourErr := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if dateErr != nil || hourErr != nil || !(h >= 0 && h <= 24) {
			return workloadConfig{err: fmt.Errorf("无效的工作日历 %q，请使用 YYYY-MM-DD=小时数（0 到 24）", entry)}
		}
		c.calendar[d] = h
	}
	return c
}

func (c workloadConfig) capacity(day time.Time) float64 {
	if hours, ok := c.calendar[day]; ok {
		return hours
	}
	if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday || day.YearDay() == 1 {
		return 0
	}
	return c.hours
}

func workloadURI(period string, date time.Time) string {
	return pluginRoot + "workload/" + period + "/" + date.Format(time.DateOnly)
}

// Jira date fields are calendar days, not instants. Use the local date for
// "today" and date-only UTC values for arithmetic, including across DST.
type workload struct {
	godeplugin.ScheduleView
	anchor, start, end time.Time
	todayTasks         []godeplugin.ScheduleTask
}

func (p *AtlassianPlugin) loadWorkload(ctx context.Context, cl *CloudClient, period, date string) (*workload, error) {
	p.mu.RLock()
	cfg := p.workloadConfig
	p.mu.RUnlock()
	if cfg.err != nil {
		return nil, cfg.err
	}
	anchor, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return nil, fmt.Errorf("无效的工时日期 %q", date)
	}
	w := &workload{anchor: anchor, start: anchor, end: anchor}
	w.Period, w.Today = period, time.Now().Format(time.DateOnly)
	switch period {
	case "day":
	case "week":
		daysSinceMonday := (int(anchor.Weekday()) + 6) % 7
		w.start = anchor.AddDate(0, 0, -daysSinceMonday)
		w.end = w.start.AddDate(0, 0, 6)
	case "month":
		w.start = anchor.AddDate(0, 0, 1-anchor.Day())
		w.end = w.start.AddDate(0, 1, -1)
	default:
		return nil, fmt.Errorf("无效的工时周期 %q", period)
	}
	for d := w.start; !d.After(w.end); d = d.AddDate(0, 0, 1) {
		if hours := cfg.capacity(d); hours > 0 || period == "day" {
			w.Days = append(w.Days, godeplugin.ScheduleDay{
				Date: d.Format(time.DateOnly), Capacity: hours, DocumentURI: workloadURI("day", d),
			})
		}
	}
	if err := w.search(ctx, cl, cfg); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *workload) search(ctx context.Context, cl *CloudClient, cfg workloadConfig) error {
	jql := "assignee = currentUser()"
	if !cfg.allIssues {
		jql += " AND issuetype in subTaskIssueTypes()"
	}
	// Include completed scheduled work. Only fully undated issues need
	// a status restriction, since no date range can bound that group.
	jql += fmt.Sprintf(` AND ((cf[%[1]s] <= "%[3]s" AND duedate >= "%[2]s")`+
		` OR (cf[%[1]s] IS EMPTY AND duedate >= "%[2]s" AND duedate <= "%[3]s")`+
		` OR (duedate IS EMPTY AND cf[%[1]s] >= "%[2]s" AND cf[%[1]s] <= "%[3]s")`+
		` OR (cf[%[1]s] IS EMPTY AND duedate IS EMPTY AND statusCategory != Done)) ORDER BY key ASC`,
		cfg.startField, w.start.Format(time.DateOnly), w.end.Format(time.DateOnly))
	startField := "customfield_" + cfg.startField
	request := map[string]any{
		"jql": jql, "maxResults": 100,
		"fields": []string{"summary", "status", "duedate", startField, "timeoriginalestimate", "timespent"},
	}
	seenTokens := make(map[string]bool)
	seenKeys := make(map[string]bool)
	for {
		var page struct {
			Issues []struct {
				Key    string
				Fields map[string]json.RawMessage
			}
			NextPageToken string
			IsLast        *bool
		}
		if err := cl.doJSON(ctx, http.MethodPost, "/rest/api/3/search/jql", request, &page); err != nil {
			return err
		}
		for _, issue := range page.Issues {
			if issue.Key == "" || seenKeys[issue.Key] {
				continue
			}
			seenKeys[issue.Key] = true
			if err := w.addIssue(cfg, startField, issue.Key, issue.Fields); err != nil {
				return err
			}
		}
		last := page.NextPageToken == ""
		if page.IsLast != nil {
			last = *page.IsLast
		}
		if last {
			return nil
		}
		if page.NextPageToken == "" || seenTokens[page.NextPageToken] {
			return fmt.Errorf("Jira 分页标记缺失或重复，无法汇总全部任务")
		}
		seenTokens[page.NextPageToken] = true
		request["nextPageToken"] = page.NextPageToken
	}
}

func (w *workload) addIssue(cfg workloadConfig, startField, key string, fields map[string]json.RawMessage) error {
	task := godeplugin.ScheduleTask{
		ID:          key,
		DocumentURI: pluginRoot + "jira/" + key,
		ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台登记工时", Payload: key + "|worklog"},
	}
	var estimate, spent *int64
	var status struct {
		Name           string
		StatusCategory struct{ Key string }
	}
	for name, dst := range map[string]any{
		"summary": &task.Title, "status": &status, startField: &task.StartDate,
		"duedate": &task.EndDate, "timeoriginalestimate": &estimate, "timespent": &spent,
	} {
		if raw := fields[name]; raw != nil {
			if err := json.Unmarshal(raw, dst); err != nil {
				return fmt.Errorf("解析 %s 的 Jira 字段 %s 失败: %w", key, name, err)
			}
		}
	}
	task.Status, task.Tone = status.Name, statusTone(status.StatusCategory.Key)
	task.Incomplete = estimate == nil || *estimate < 0
	task.Detail = "原始预估 " + jiraTimeDuration("", estimate)
	if task.Incomplete {
		task.Detail = "原始预估待补全"
	}
	if spent != nil {
		task.Detail += " · 工单累计 " + jiraTimeDuration("", spent)
	}
	pending := func(reason string) {
		w.Pending = append(w.Pending, godeplugin.LinkedItem{
			ID:          key,
			Title:       task.Title,
			DocumentURI: task.DocumentURI,
			ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台补全", Payload: key + "|worklog"},
			Subtitle:    reason,
			SidebarTab:  "jira",
		})
	}
	start, startErr := time.Parse(time.DateOnly, task.StartDate)
	end, endErr := time.Parse(time.DateOnly, task.EndDate)
	if startErr != nil || endErr != nil {
		var missing []string
		if startErr != nil {
			missing = append(missing, "开始日期")
		}
		if endErr != nil {
			missing = append(missing, "截止日期")
		}
		if task.Incomplete {
			missing = append(missing, "原始预估")
		}
		pending("请补全" + strings.Join(missing, "、"))
		return nil
	}
	if end.Before(start) {
		pending("截止日期早于开始日期")
		return nil
	}
	// The denominator covers the entire issue, not just the displayed
	// workdays. Divide before clipping and round only when displaying.
	workdays := 0
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		if cfg.capacity(d) > 0 {
			workdays++
		}
	}
	if workdays == 0 {
		pending("排期内没有工作日")
		return nil
	}
	var daily float64
	if !task.Incomplete {
		daily = float64(*estimate) / 3600 / float64(workdays)
	}
	visible := 0
	for i := range w.Days {
		day := &w.Days[i]
		if day.Capacity == 0 || day.Date < task.StartDate || day.Date > task.EndDate {
			continue
		}
		visible++
		day.Planned += daily
		day.Incomplete = day.Incomplete || task.Incomplete
		if day.Date == w.Today {
			task.Hours = daily
			w.todayTasks = append(w.todayTasks, task)
		}
	}
	if visible > 0 {
		task.Hours = daily * float64(visible)
		w.Tasks = append(w.Tasks, task)
		if task.Incomplete {
			pending("请补全原始预估")
		}
	}
	return nil
}
