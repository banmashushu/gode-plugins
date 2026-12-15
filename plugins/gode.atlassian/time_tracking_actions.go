package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const jiraTimeInput = "2006-01-02 15:04"

// Keep site-defined day/week lengths on Jira's side. Unitless input is
// ambiguous because the default unit can be changed by an administrator.
var jiraDurationRE = regexp.MustCompile(`^(\d+w)?\s*(\d+d)?\s*(\d+h)?\s*(\d+m)?$`)

func parseJiraDuration(input string) (string, error) {
	text := strings.ToLower(strings.TrimSpace(input))
	parts := jiraDurationRE.FindStringSubmatch(text)
	if parts == nil || text == "" {
		return "", fmt.Errorf("请输入带单位的时长，单位为 w、d、h、m，如 1d 2h 30m")
	}
	return strings.Join(strings.Fields(strings.Join(parts[1:], " ")), " "), nil
}

func parseWorklogDuration(input string) (string, error) {
	duration, err := parseJiraDuration(input)
	if err != nil {
		return "", err
	}
	if !strings.ContainsAny(duration, "123456789") {
		return "", fmt.Errorf("工时必须大于零")
	}
	return duration, nil
}

func (p *AtlassianPlugin) executeTimeAction(ctx context.Context, cl *CloudClient, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	var res godeplugin.ActionExecuteResult
	key := params.Payload
	var suggested string
	var hasDefault bool
	if params.ActionID == "time_log" {
		// Only the open action carries a suggested duration. Submissions
		// still require the plain issue key and the user's form values.
		key, suggested, hasDefault = strings.Cut(key, "|")
	}
	key = strings.ToUpper(strings.TrimSpace(key))
	source := jiraTimeURI("time", key)
	if (params.ActionID == "time_log" || params.ActionID == "time_log_submit") && params.DocumentURI == jiraTimeURI("jira", key) {
		source = params.DocumentURI
	}
	if !jiraKeyExactRe.MatchString(key) || (params.DocumentURI != "" && params.DocumentURI != source) {
		return res, fmt.Errorf("请从对应的 Jira 工单重新打开工时页面")
	}
	form := &godeplugin.PromptFormSpec{DocumentURI: source, Payload: key, SubmitActionID: params.ActionID + "_submit"}
	switch params.ActionID {
	case "time_estimate":
		issue, err := cl.jiraTimeIssue(ctx, key)
		if err != nil {
			return res, err
		}
		form.Title = key + " · 修改原始预估"
		form.Description = "仅提交原始预估。首次登记工时前，Jira 可能同步调整剩余预估。"
		form.SubmitLabel = "保存预估"
		form.Fields = []godeplugin.PromptFormField{
			{Key: "originalEstimate", Label: "原始预估（周 w、天 d、小时 h、分钟 m）", Type: "string", Default: issue.originalEstimate(), Placeholder: "1d 2h 30m", Required: true},
		}
		res.OpenPromptForm = form
		return res, nil
	case "time_log":
		if hasDefault {
			suggested, _ = parseWorklogDuration(suggested)
		} else if issue, err := cl.jiraTimeIssue(ctx, key); err == nil {
			// Tabs opened before the upgrade only send a key. A failed
			// lookup must not prevent entering a duration manually.
			suggested = issue.worklogDefault()
		}
		form.Title = key + " · 登记工时"
		form.Description = "登记后，Jira 会自动扣减剩余预估。"
		if suggested != "" {
			form.Description = "已按预估填入时长，可修改。登记后 Jira 会自动扣减剩余预估。"
		}
		form.SubmitLabel = "确认登记"
		form.Fields = []godeplugin.PromptFormField{
			{Key: "timeSpent", Label: "本次工时", Type: "string", Default: suggested, Placeholder: "例如 1h 30m", Required: true},
			{Key: "started", Label: "开始时间（本地时间）", Type: "string", Default: time.Now().Format(jiraTimeInput), Placeholder: "YYYY-MM-DD HH:MM", Required: true},
			{Key: "comment", Label: "工作说明（可选）", Type: "multiline"},
		}
		res.OpenPromptForm = form
		return res, nil
	case "time_edit":
		opts, err := cl.ownWorklogOptions(ctx, key)
		if err != nil {
			return res, err
		}
		if len(opts) == 0 {
			res.Toast, res.ToastTone = "你在此工单上还没有工时记录", "info"
			return res, nil
		}
		form.Title = key + " · 修改我的工时"
		form.Description = "只修改所选记录的时长。Jira 会按差额自动调整剩余预估。"
		form.SubmitLabel = "保存工时"
		form.Fields = []godeplugin.PromptFormField{
			{Key: "worklog", Label: "选择记录（编号、开始时间、原时长）", Type: "enum", Options: opts, Required: true},
			{Key: "timeSpent", Label: "修改后的时长", Type: "string", Placeholder: "例如 1h 30m", Required: true},
		}
		res.OpenPromptForm = form
		return res, nil
	case "time_estimate_submit":
		duration, err := parseJiraDuration(params.FormValues["originalEstimate"])
		if err != nil {
			return res, err
		}
		// Use edit, not a replacement of the entire time-tracking field.
		update := map[string]any{"timetracking": []any{map[string]any{"edit": map[string]string{"originalEstimate": duration}}}}
		if err := cl.doJSON(ctx, http.MethodPut, "/rest/api/3/issue/"+url.PathEscape(key), map[string]any{"update": update}, nil); err != nil {
			return res, fmt.Errorf("原始预估保存失败，请检查工单编辑权限与时间跟踪字段。%w", err)
		}
		res.Toast = key + " 原始预估已更新"
	case "time_log_submit", "time_edit_submit":
		edit := params.ActionID == "time_edit_submit"
		if err := cl.saveJiraWorklog(ctx, key, params.FormValues, edit); err != nil {
			return res, err
		}
		res.Toast = key + " 已登记工时"
		if edit {
			res.Toast = key + " 工时已更新"
		}
	default:
		return res, fmt.Errorf("未知操作 %q", params.ActionID)
	}
	res.ToastTone, res.RefreshDocument, res.RefreshView = "ok", true, true
	res.RefreshTabs = []string{"jira", "workload"}
	// Refresh the originating tab in place. Invalidate its counterpart so
	// an already open time/issue tab also shows the new totals on return.
	other := jiraTimeURI("jira", key)
	if source == other {
		other = jiraTimeURI("time", key)
	}
	res.InvalidateDocumentPrefixes = []string{other, jiraTimeURI("history", key), pluginRoot + "plan/" + key, pluginRoot + "workload/"}
	return res, nil
}

func (log jiraWorklog) option() string {
	return fmt.Sprintf("#%s · %s · %s", log.ID, jiraTimeLocal(log.Started), log.duration())
}

func (cl *CloudClient) ownWorklogOptions(ctx context.Context, key string) ([]string, error) {
	me, err := cl.Myself(ctx)
	if err != nil {
		return nil, err
	}
	if me.AccountID == "" {
		return nil, fmt.Errorf("无法确认当前 Jira 账号")
	}
	logs, err := jiraActivityPages[jiraWorklog](ctx, cl, key, "worklog")
	if err != nil {
		return nil, err
	}
	var opts []string
	for i := len(logs) - 1; i >= 0; i-- {
		if logs[i].Author.AccountID == me.AccountID && logs[i].ID != "" {
			opts = append(opts, logs[i].option())
		}
	}
	return opts, nil
}

// Re-read the selected worklog on submission. Never trust the picker alone:
// a user with Edit All Worklogs could otherwise submit somebody else's ID.
func (cl *CloudClient) checkedWorklogPath(ctx context.Context, base, selected string) (string, error) {
	prefix, _, _ := strings.Cut(selected, " · ")
	id := strings.TrimPrefix(prefix, "#")
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return "", fmt.Errorf("请选择要修改的工时记录")
	}
	me, err := cl.Myself(ctx)
	if err != nil {
		return "", err
	}
	path := base + "/" + id
	var log jiraWorklog
	if err := cl.doJSON(ctx, http.MethodGet, path, nil, &log); err != nil {
		return "", err
	}
	if me.AccountID == "" || log.Author.AccountID != me.AccountID || log.ID != id {
		return "", fmt.Errorf("只能修改当前账号的工时记录")
	}
	if log.option() != selected {
		return "", fmt.Errorf("工时记录已变更，请重新打开表单确认")
	}
	return path, nil
}

func (cl *CloudClient) saveJiraWorklog(ctx context.Context, key string, values map[string]string, edit bool) error {
	duration, err := parseWorklogDuration(values["timeSpent"])
	if err != nil {
		return err
	}
	method := http.MethodPost
	path := "/rest/api/3/issue/" + url.PathEscape(key) + "/worklog"
	body := map[string]any{"timeSpent": duration}
	if edit {
		method = http.MethodPut
		path, err = cl.checkedWorklogPath(ctx, path, values["worklog"])
		if err != nil {
			return err
		}
	} else {
		start := strings.TrimSpace(values["started"])
		t, err := time.ParseInLocation(jiraTimeInput, start, time.Local)
		if err != nil || t.Format(jiraTimeInput) != start {
			return fmt.Errorf("请输入有效的本地开始时间，如 2026-09-04 12:30")
		}
		body["started"] = t.Format("2006-01-02T15:04:05.000-0700")
		if comment := strings.TrimSpace(values["comment"]); comment != "" {
			body["comment"] = MarkdownToSimpleADF(comment)
		}
	}
	if err := cl.doJSON(ctx, method, path+"?adjustEstimate=auto", body, nil); err != nil {
		return fmt.Errorf("工时保存失败，请检查项目工时权限。%w", err)
	}
	return nil
}
