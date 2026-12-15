package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Return an error so the host can keep the form and the user's selections open.
func transitionValidationError(body []byte) error {
	var problem struct {
		ErrorMessages []string          `json:"errorMessages"`
		Errors        map[string]string `json:"errors"`
	}
	if json.Unmarshal(body, &problem) == nil {
		parts := problem.ErrorMessages
		for _, k := range slices.Sorted(maps.Keys(problem.Errors)) {
			parts = append(parts, k+"："+problem.Errors[k])
		}
		if msg := strings.TrimSpace(strings.Join(parts, " ")); msg != "" {
			return fmt.Errorf("Jira 校验未通过（400）：%s", truncateRunes(msg, 360))
		}
	}
	return fmt.Errorf("Jira 校验未通过（400），请检查目标状态与必填项")
}

// allowedValues may contain strings or objects, depending on the Jira field.
// Only decode the choices for fields that actually need input.
type jiraTransitionField struct {
	Name          string          `json:"name"`
	Required      bool            `json:"required"`
	Operations    []string        `json:"operations"`
	AllowedValues json.RawMessage `json:"allowedValues"`
	Schema        struct {
		Type string `json:"type"`
	} `json:"schema"`
}

type transitionOption struct {
	ID, Name, Value string
	Disabled        bool
	Children        []transitionOption
}

type transitionChoice struct {
	ID    string            `json:"id"`
	Child *transitionChoice `json:"child,omitempty"`
}

type transitionInput struct {
	godeplugin.PromptFormField
	choices map[string]transitionChoice
}

func (tr JiraTransition) needsInput(id string, f jiraTransitionField) bool {
	if f.Required {
		return true
	}
	// Workflow validators can make task classification mandatory at resolution
	// without setting required in the screen metadata. Field IDs vary by site.
	_, resolving := tr.Fields["resolution"]
	if !resolving && tr.To.StatusCategory.Key != "done" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(f.Name)) {
	case "任务分类", "任務分類", "task category", "task classification":
		return f.Schema.Type == "option-with-child" || f.Schema.Type == "option"
	}
	return false
}

// An option label is only a UI value. Resolve it against the current screen,
// including its parent, rather than treating input as arbitrary Jira JSON.
func (in *transitionInput) addChoice(label string, choice transitionChoice) error {
	if label == "" || choice.ID == "" {
		return fmt.Errorf("「%s」的可选项不完整，请在 Jira 网页完成变更", in.Label)
	}
	if _, exists := in.choices[label]; exists {
		return fmt.Errorf("「%s」有同名选项，请在 Jira 网页完成变更", in.Label)
	}
	in.Options = append(in.Options, label)
	in.choices[label] = choice
	return nil
}

func makeTransitionInput(id string, f jiraTransitionField) (transitionInput, error) {
	in := transitionInput{PromptFormField: godeplugin.PromptFormField{Key: id, Label: cmp.Or(f.Name, id), Type: "enum", Required: true}}
	if len(f.Operations) > 0 && !slices.Contains(f.Operations, "set") {
		return in, fmt.Errorf("「%s」不可在此处编辑，请在 Jira 网页补齐", in.Label)
	}
	switch f.Schema.Type {
	case "resolution", "option", "option-with-child", "priority":
		var options []transitionOption
		if json.Unmarshal(f.AllowedValues, &options) == nil {
			in.choices = make(map[string]transitionChoice)
			for _, o := range options {
				if o.Disabled {
					continue
				}
				name := strings.TrimSpace(cmp.Or(o.Name, o.Value))
				if len(o.Children) == 0 {
					if err := in.addChoice(name, transitionChoice{ID: o.ID}); err != nil {
						return in, err
					}
					continue
				}
				for _, child := range o.Children {
					if child.Disabled {
						continue
					}
					childName := strings.TrimSpace(cmp.Or(child.Name, child.Value))
					if name == "" || childName == "" || child.ID == "" {
						continue
					}
					value := transitionChoice{ID: o.ID, Child: &transitionChoice{ID: child.ID}}
					if err := in.addChoice(name+" / "+childName, value); err != nil {
						return in, err
					}
				}
			}
		}
		if len(in.Options) == 0 {
			return in, fmt.Errorf("Jira 未提供「%s」的可选项，请在 Jira 网页完成变更", in.Label)
		}
	case "string", "date":
		in.Type = "string"
		if f.Schema.Type == "date" {
			in.Placeholder = "YYYY-MM-DD"
		}
	default:
		return in, fmt.Errorf("请先在 Jira 网页填写「%s」后重试", in.Label)
	}
	return in, nil
}

func (c *CloudClient) transitionInputs(ctx context.Context, key string, tr JiraTransition) ([]transitionInput, error) {
	var ids []string
	for id, f := range tr.Fields {
		if tr.needsInput(id, f) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.Sort(ids)
	if i := slices.Index(ids, "resolution"); i > 0 {
		ids[0], ids[i] = ids[i], ids[0]
	}
	// Never replace a value the issue already has (including its summary).
	var issue struct{ Fields map[string]json.RawMessage }
	path := "/rest/api/3/issue/" + url.PathEscape(key) + "?fields=" + url.QueryEscape(strings.Join(ids, ","))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &issue); err != nil {
		return nil, err
	}
	var inputs []transitionInput
	for _, id := range ids {
		switch strings.TrimSpace(string(issue.Fields[id])) {
		case "", "null", `""`, "[]", "{}":
		default:
			continue
		}
		in, err := makeTransitionInput(id, tr.Fields[id])
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, in)
	}
	return inputs, nil
}

func transitionValues(inputs []transitionInput, values map[string]string) (map[string]any, error) {
	out := make(map[string]any, len(inputs))
	for _, in := range inputs {
		v := strings.TrimSpace(values[in.Key])
		if v == "" {
			return nil, fmt.Errorf("请填写「%s」", in.Label)
		}
		if in.Type == "enum" {
			choice, ok := in.choices[v]
			if !ok {
				return nil, fmt.Errorf("「%s」的选项已失效，请重新选择", in.Label)
			}
			out[in.Key] = choice
		} else {
			out[in.Key] = v
		}
	}
	if len(out) != len(values) {
		return nil, fmt.Errorf("工单字段已变化，请重新打开状态变更并确认")
	}
	return out, nil
}

func transitionFieldsForm(key string, tr JiraTransition, inputs []transitionInput) godeplugin.ActionExecuteResult {
	form := &godeplugin.PromptFormSpec{
		Title:          fmt.Sprintf("%s · %s", key, tr.Name),
		Description:    fmt.Sprintf("目标状态为「%s」。请补充以下必填项，确认后提交到 Jira。", tr.To.Name),
		SubmitLabel:    "确认变更",
		SubmitActionID: "transition_fields_submit",
		DocumentURI:    pluginRoot + "jira/" + key,
		Payload:        key + "|" + tr.ID,
	}
	for _, in := range inputs {
		form.Fields = append(form.Fields, in.PromptFormField)
	}
	return godeplugin.ActionExecuteResult{OpenPromptForm: form}
}

func (p *AtlassianPlugin) buildTransitionForm(ctx context.Context, cl *CloudClient, key string) (godeplugin.ActionExecuteResult, error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if !jiraKeyExactRe.MatchString(key) {
		return godeplugin.ActionExecuteResult{}, fmt.Errorf("无效的 Jira 工单号")
	}
	trs, err := cl.GetJiraTransitions(ctx, key)
	if err != nil {
		return godeplugin.ActionExecuteResult{}, fmt.Errorf("获取状态列表失败：%w", err)
	}
	if len(trs) == 0 {
		return godeplugin.ActionExecuteResult{Toast: "该工单暂无可用状态转换", ToastTone: "info"}, nil
	}
	if len(trs) == 1 {
		inputs, err := cl.transitionInputs(ctx, key, trs[0])
		if err != nil {
			return godeplugin.ActionExecuteResult{}, err
		}
		if len(inputs) > 0 {
			return transitionFieldsForm(key, trs[0], inputs), nil
		}
	}
	opts := make([]string, 0, len(trs))
	for _, tr := range trs {
		opts = append(opts, fmt.Sprintf("%s:%s (%s)", tr.ID, tr.Name, tr.To.Name))
	}
	field := godeplugin.PromptFormField{Key: "transition", Label: "目标状态", Type: "enum", Options: opts, Required: true}
	if len(opts) == 1 {
		field.Default = opts[0]
	}
	return godeplugin.ActionExecuteResult{OpenPromptForm: &godeplugin.PromptFormSpec{
		Title:          fmt.Sprintf("变更 %s 状态", key),
		Description:    "确认后变更状态。如需补充字段，会先让你填写并再次确认。",
		SubmitLabel:    "确认变更",
		SubmitActionID: "transition_submit",
		DocumentURI:    pluginRoot + "jira/" + key,
		Payload:        key,
		Fields:         []godeplugin.PromptFormField{field},
	}}, nil
}

func (p *AtlassianPlugin) submitTransition(ctx context.Context, cl *CloudClient, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	var res godeplugin.ActionExecuteResult
	key, id, _ := strings.Cut(params.Payload, "|")
	withFields := params.ActionID == "transition_fields_submit"
	if !withFields {
		id, _, _ = strings.Cut(strings.TrimSpace(params.FormValues["transition"]), ":")
	}
	if !jiraKeyExactRe.MatchString(key) || params.DocumentURI != pluginRoot+"jira/"+key || id == "" {
		return res, fmt.Errorf("请从对应的 Jira 工单重新选择目标状态")
	}
	// Reload the selected action before each write. The workflow, issue fields
	// or permitted options may have changed while the dialog was open.
	trs, err := cl.GetJiraTransitions(ctx, key)
	if err != nil {
		return res, err
	}
	i := slices.IndexFunc(trs, func(t JiraTransition) bool { return t.ID == id })
	if i < 0 {
		return res, fmt.Errorf("该状态转换已不可用，请刷新工单后重试")
	}
	inputs, err := cl.transitionInputs(ctx, key, trs[i])
	if err != nil {
		return res, err
	}
	var values map[string]string
	if withFields {
		values = params.FormValues
	} else if len(inputs) > 0 {
		return transitionFieldsForm(key, trs[i], inputs), nil
	}
	fields, err := transitionValues(inputs, values)
	if err != nil {
		return res, err
	}
	if err := cl.transitionJiraIssue(ctx, key, id, fields); err != nil {
		return res, fmt.Errorf("状态变更失败：%w", err)
	}
	return godeplugin.ActionExecuteResult{
		Toast: key + " 状态已更新", ToastTone: "ok",
		InvalidateDocumentPrefixes: []string{pluginRoot + "history/" + key, pluginRoot + "workload/"},
		RefreshDocument:            true, RefreshView: true, RefreshTabs: []string{"jira", "workload"},
	}, nil
}
