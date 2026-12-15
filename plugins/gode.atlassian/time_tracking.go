package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const jiraTimeFields = "timetracking,timeoriginalestimate,timeestimate,timespent"

// Seconds are nullable. Zero remaining is different from no estimate.
type JiraTimeTracking struct {
	OriginalEstimate         string `json:"originalEstimate"`
	OriginalEstimateSeconds  *int64 `json:"originalEstimateSeconds"`
	RemainingEstimate        string `json:"remainingEstimate"`
	RemainingEstimateSeconds *int64 `json:"remainingEstimateSeconds"`
	TimeSpent                string `json:"timeSpent"`
	TimeSpentSeconds         *int64 `json:"timeSpentSeconds"`
}

func jiraTimeURI(kind, key string) string {
	return pluginRoot + kind + "/" + url.PathEscape(key)
}

// Jira returns timestamps with its own offset. Match the local wall clock
// used by the start-time field even when the Jira profile zone differs.
func jiraTimeLocal(iso string) string {
	for _, layout := range []string{"2006-01-02T15:04:05-0700", time.RFC3339} {
		if t, err := time.Parse(layout, iso); err == nil {
			return t.Local().Format(jiraTimeInput)
		}
	}
	return shortTime(iso)
}

func jiraTimeDuration(display string, seconds *int64) string {
	// Jira knows the site's working hours per day and working days per week.
	if text := strings.TrimSpace(display); text != "" {
		return text
	}
	if seconds == nil {
		return ""
	}
	s := *seconds
	var parts []string
	if s >= 3600 {
		parts = append(parts, fmt.Sprintf("%dh", s/3600))
	}
	if s/60%60 != 0 || s == 0 {
		parts = append(parts, fmt.Sprintf("%dm", s/60%60))
	}
	if s%60 != 0 {
		parts = append(parts, fmt.Sprintf("%ds", s%60))
	}
	return strings.Join(parts, " ")
}

func (issue JiraIssue) originalEstimate() string {
	f := &issue.Fields
	return jiraTimeDuration(f.TimeTracking.OriginalEstimate, cmp.Or(f.TimeTracking.OriginalEstimateSeconds, f.TimeOriginalEstimate))
}

// Use the estimate shown on this issue. Never replace an explicit zero
// or a partially logged issue's missing remainder with the original total.
func (issue JiraIssue) worklogDefault() string {
	f := &issue.Fields
	tracking := &f.TimeTracking
	display := strings.TrimSpace(tracking.RemainingEstimate)
	seconds := cmp.Or(tracking.RemainingEstimateSeconds, f.TimeEstimate)
	if display == "" && seconds == nil {
		spent := cmp.Or(tracking.TimeSpentSeconds, f.TimeSpent)
		if (spent != nil && *spent > 0) || strings.ContainsAny(tracking.TimeSpent, "123456789") {
			return ""
		}
		display = tracking.OriginalEstimate
		seconds = cmp.Or(tracking.OriginalEstimateSeconds, f.TimeOriginalEstimate)
	}
	if seconds != nil && (*seconds <= 0 || *seconds%60 != 0) {
		return ""
	}
	// Keep Jira's day/week units when possible. Localized display strings
	// can still be represented as hours and minutes using the numeric field.
	if duration, err := parseWorklogDuration(display); err == nil {
		return duration
	}
	return jiraTimeDuration("", seconds)
}

func (issue JiraIssue) timeSummary() string {
	f := &issue.Fields
	remaining := jiraTimeDuration(f.TimeTracking.RemainingEstimate, cmp.Or(f.TimeTracking.RemainingEstimateSeconds, f.TimeEstimate))
	spent := jiraTimeDuration(f.TimeTracking.TimeSpent, cmp.Or(f.TimeTracking.TimeSpentSeconds, f.TimeSpent))
	return fmt.Sprintf("原始预估 **%s** · 剩余预估 **%s** · 已用工时 **%s**", cmp.Or(issue.originalEstimate(), "未设置"), cmp.Or(remaining, "未设置"), cmp.Or(spent, "—"))
}

func addJiraTimeDetails(doc *godeplugin.DocumentView, issue JiraIssue) {
	doc.MarkdownBody = fmt.Sprintf("%s · [管理工时](%s) · [改动历史](%s)\n\n%s",
		issue.timeSummary(), jiraTimeURI("time", issue.Key), jiraTimeURI("history", issue.Key), doc.MarkdownBody)
}

func issueDetails(issue JiraIssue) *godeplugin.DocumentDetails {
	f := &issue.Fields
	total := cmp.Or(f.TimeTracking.OriginalEstimateSeconds, f.TimeOriginalEstimate)
	spent := cmp.Or(f.TimeTracking.TimeSpentSeconds, f.TimeSpent)
	d := &godeplugin.DocumentDetails{Heading: "工单信息", BodyHeading: "任务描述", Estimate: issue.originalEstimate(), Spent: jiraTimeDuration(f.TimeTracking.TimeSpent, spent),
		Remaining: jiraTimeDuration(f.TimeTracking.RemainingEstimate, cmp.Or(f.TimeTracking.RemainingEstimateSeconds, f.TimeEstimate))}
	if total != nil && *total > 0 && spent != nil {
		d.Progress = min(1, max(0, float32(*spent)/float32(*total)))
	}
	return d
}

type jiraWorklog struct {
	ID               string          `json:"id"`
	Author           JiraUser        `json:"author"`
	Started          string          `json:"started"`
	TimeSpent        string          `json:"timeSpent"`
	TimeSpentSeconds *int64          `json:"timeSpentSeconds"`
	Comment          json.RawMessage `json:"comment"`
}

func (log jiraWorklog) duration() string {
	return jiraTimeDuration(log.TimeSpent, log.TimeSpentSeconds)
}

func (cl *CloudClient) jiraTimeIssue(ctx context.Context, key string) (JiraIssue, error) {
	var issue JiraIssue
	err := cl.doJSON(ctx, http.MethodGet, "/rest/api/3/issue/"+url.PathEscape(key)+"?fields=summary,"+jiraTimeFields, nil, &issue)
	return issue, err
}

func (p *AtlassianPlugin) openTimeDocument(ctx context.Context, cl *CloudClient, kind, key string) (godeplugin.DocumentView, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if !jiraKeyExactRe.MatchString(key) {
		return godeplugin.DocumentView{}, fmt.Errorf("无效的 Jira 工单号 %q", key)
	}
	doc := godeplugin.DocumentView{
		URI: jiraTimeURI(kind, key), KindBadge: "Jira", ExternalURL: cl.SiteURL + "/browse/" + key,
	}
	switch kind {
	case "time":
		issue, err := cl.jiraTimeIssue(ctx, key)
		if err != nil {
			return godeplugin.DocumentView{}, err
		}
		doc.TabTitle = key + " 工时"
		doc.Title = key + " · 预估与工时 " + issue.Fields.Summary
		doc.Actions = []godeplugin.ActionButton{
			{ID: "time_estimate", Label: "修改原始预估", Payload: key},
			{ID: "time_log", Label: "登记工时", Primary: true, Payload: key + "|" + issue.worklogDefault()},
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n\n[返回工单](%s) · [改动历史](%s)\n\n", issue.timeSummary(), jiraTimeURI("jira", key), jiraTimeURI("history", key))
		logs, err := jiraActivityPages[jiraWorklog](ctx, cl, key, "worklog")
		switch {
		case err != nil:
			fmt.Fprintf(&b, "工时记录加载失败，请检查工时跟踪配置与访问权限。\n\n%s", jiraTimeText(err.Error()))
		case len(logs) == 0:
			b.WriteString("暂无可见的工时记录。")
		default:
			doc.Actions = append(doc.Actions, godeplugin.ActionButton{ID: "time_edit", Label: "修改我的工时", Payload: key})
			fmt.Fprintf(&b, "## 工时记录（%d）\n\n", len(logs))
			for i := len(logs) - 1; i >= 0; i-- {
				log := logs[i]
				fmt.Fprintf(&b, "### %s · %s · %s · #%s\n\n", jiraTimeLocal(log.Started), jiraTimeText(cmp.Or(log.Author.DisplayName, "未知用户")), log.duration(), log.ID)
				if comment := ADFToMarkdown(log.Comment, nil); comment != "" {
					fmt.Fprintf(&b, "%s\n\n", comment)
				}
			}
		}
		doc.MarkdownBody = b.String()
	case "history":
		doc.TabTitle = key + " 历史"
		doc.Title = key + " 改动历史"
		changes, err := jiraActivityPages[jiraChange](ctx, cl, key, "changelog")
		if err != nil {
			return godeplugin.DocumentView{}, fmt.Errorf("获取改动历史失败，请检查工单查看权限。%w", err)
		}
		doc.MarkdownBody = jiraHistoryMarkdown(key, changes)
	default:
		return godeplugin.DocumentView{}, fmt.Errorf("未知文档类型 %q", kind)
	}
	doc.Actions = append(doc.Actions, godeplugin.ActionButton{ID: "refresh", Label: "刷新", Payload: key})
	return doc, nil
}

// Both endpoints page from the oldest entry. Use the number actually returned
// for the next offset, never a remote nextPage URL or the requested page size.
func jiraActivityPages[T any](ctx context.Context, cl *CloudClient, key, resource string) ([]T, error) {
	var rows []T
	for {
		var page struct {
			StartAt  int    `json:"startAt"`
			Total    int    `json:"total"`
			IsLast   *bool  `json:"isLast"`
			NextPage string `json:"nextPage"`
			Values   []T    `json:"values"`
			Worklogs []T    `json:"worklogs"`
		}
		path := fmt.Sprintf("/rest/api/3/issue/%s/%s?startAt=%d&maxResults=100", url.PathEscape(key), resource, len(rows))
		if err := cl.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		if page.StartAt != len(rows) {
			return nil, fmt.Errorf("Jira 返回了错误的分页位置 %d", page.StartAt)
		}
		items := page.Values
		if resource == "worklog" {
			items = page.Worklogs
		}
		rows = append(rows, items...)
		more := len(rows) < page.Total || page.NextPage != ""
		if page.IsLast != nil {
			more = !*page.IsLast
		}
		if !more {
			return rows, nil
		}
		if len(items) == 0 {
			return nil, fmt.Errorf("Jira 未能返回下一页%s数据", resource)
		}
	}
}
