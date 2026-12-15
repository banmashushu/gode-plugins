package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (p *AtlassianPlugin) ListMCPTools(context.Context) ([]godeplugin.MCPToolDef, error) {
	return []godeplugin.MCPToolDef{
		{
			Name:        "jira_search",
			Description: "Search Jira Cloud issues using JQL or a free-text query.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"jql":{"type":"string","description":"JQL query string"},"max_results":{"type":"integer","description":"Max issues to return (default 20)"}}}`),
		},
		{
			Name:        "jira_get_issue",
			Description: "Fetch full Jira Cloud issue details (Markdown description, comments, and linked Confluence pages).",
			InputSchema: json.RawMessage(`{"type":"object","required":["key"],"properties":{"key":{"type":"string","description":"Jira issue key, e.g. PROJ-123"}}}`),
		},
		{
			Name:        "jira_transition_issue",
			Description: "Transition a Jira Cloud issue to a new workflow status (by transition ID or target status name).",
			Risk:        "write",
			InputSchema: json.RawMessage(`{"type":"object","required":["key","status"],"properties":{"key":{"type":"string"},"status":{"type":"string","description":"Transition ID or target status name"},"fields":{"type":"object","additionalProperties":{"type":"string"},"description":"Required transition field IDs to explicit choices, using the shown labels. Use Parent / Child for cascading choices."}}}`),
		},
		{
			Name:        "jira_add_comment",
			Description: "Post a Markdown comment on a Jira Cloud issue.",
			Risk:        "write",
			InputSchema: json.RawMessage(`{"type":"object","required":["key","body"],"properties":{"key":{"type":"string"},"body":{"type":"string","description":"Comment Markdown text"}}}`),
		},
		{
			Name:        "confluence_search",
			Description: "Search Confluence Cloud pages using text query and optional space key.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"space_key":{"type":"string"},"limit":{"type":"integer"}}}`),
		},
		{
			Name:        "confluence_get_page",
			Description: "Fetch a Confluence Cloud page by ID and return its content as GitHub Flavored Markdown.",
			InputSchema: json.RawMessage(`{"type":"object","required":["page_id"],"properties":{"page_id":{"type":"string"}}}`),
		},
		{
			Name:        "confluence_list_children",
			Description: "List child pages under a Confluence Cloud page ID.",
			InputSchema: json.RawMessage(`{"type":"object","required":["page_id"],"properties":{"page_id":{"type":"string"}}}`),
		},
	}, nil
}

func (p *AtlassianPlugin) CallMCPTool(ctx context.Context, params godeplugin.MCPToolCallParams) (godeplugin.MCPToolCallResult, error) {
	cl, defaultJQL, defaultSpace := p.getClient()
	if cl == nil || !cl.Configured() {
		return mcpErr("Atlassian Cloud 插件未配置站点/凭据"), nil
	}

	switch params.Name {
	case "jira_search":
		var in struct {
			JQL        string `json:"jql"`
			MaxResults int    `json:"max_results"`
		}
		_ = json.Unmarshal(params.Arguments, &in)
		jql := strings.TrimSpace(in.JQL)
		if jql == "" {
			jql = defaultJQL
		}
		issues, err := cl.SearchJira(ctx, jql, in.MaxResults)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(issues), nil

	case "jira_get_issue":
		var in struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.Key) == "" {
			return mcpErr("key is required"), nil
		}
		doc, err := p.openJiraDocument(ctx, cl, strings.TrimSpace(in.Key))
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpText(formatIssueAttachment(doc)), nil

	case "jira_transition_issue":
		var in struct {
			Key    string            `json:"key"`
			Status string            `json:"status"`
			Fields map[string]string `json:"fields"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Status) == "" {
			return mcpErr("key and status are required"), nil
		}
		in.Key = strings.ToUpper(strings.TrimSpace(in.Key))
		if !jiraKeyExactRe.MatchString(in.Key) {
			return mcpErr("无效的 Jira 工单号"), nil
		}
		trs, err := cl.GetJiraTransitions(ctx, in.Key)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		target := strings.TrimSpace(in.Status)
		var matched JiraTransition
		for _, tr := range trs {
			if tr.ID == target || strings.EqualFold(tr.Name, target) || strings.EqualFold(tr.To.Name, target) {
				matched = tr
				break
			}
		}
		if matched.ID == "" {
			return mcpErr(fmt.Sprintf("未找到匹配的状态转换 %q", target)), nil
		}
		inputs, err := cl.transitionInputs(ctx, in.Key, matched)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		fields, err := transitionValues(inputs, in.Fields)
		if err != nil {
			var choices []string
			for _, f := range inputs {
				choices = append(choices, fmt.Sprintf("%s (%s) %s", f.Label, f.Key, strings.Join(f.Options, "、")))
			}
			return mcpErr(err.Error() + "。请确认后提供 fields。 " + strings.Join(choices, "；")), nil
		}
		if err := cl.transitionJiraIssue(ctx, in.Key, matched.ID, fields); err != nil {
			return mcpErr(err.Error()), nil
		}
		p.persistHostState(godeplugin.HostPersistStateParams{RefreshTabs: []string{"jira", "workload"}})
		return mcpText(fmt.Sprintf("已将 %s 转换至状态 %s", in.Key, target)), nil

	case "jira_add_comment":
		var in struct {
			Key  string `json:"key"`
			Body string `json:"body"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Body) == "" {
			return mcpErr("key and body are required"), nil
		}
		if err := cl.AddJiraComment(ctx, in.Key, in.Body); err != nil {
			return mcpErr(err.Error()), nil
		}
		p.persistHostState(godeplugin.HostPersistStateParams{RefreshTabs: []string{"jira"}})
		return mcpText("已发表评论至 " + in.Key), nil

	case "confluence_search":
		var in struct {
			Query    string `json:"query"`
			SpaceKey string `json:"space_key"`
			Limit    int    `json:"limit"`
		}
		_ = json.Unmarshal(params.Arguments, &in)
		sp := strings.TrimSpace(in.SpaceKey)
		if sp == "" {
			sp = defaultSpace
		}
		pages, err := cl.SearchConfluence(ctx, in.Query, sp, in.Limit)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(pages), nil

	case "confluence_get_page":
		var in struct {
			PageID string `json:"page_id"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.PageID) == "" {
			return mcpErr("page_id is required"), nil
		}
		doc, err := p.openConfluenceDocument(ctx, cl, strings.TrimSpace(in.PageID))
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpText(fmt.Sprintf("# %s\nURL: %s\n\n%s", doc.Title, doc.ExternalURL, doc.MarkdownBody)), nil

	case "confluence_list_children":
		var in struct {
			PageID string `json:"page_id"`
		}
		if err := json.Unmarshal(params.Arguments, &in); err != nil || strings.TrimSpace(in.PageID) == "" {
			return mcpErr("page_id is required"), nil
		}
		children, err := cl.ListPageChildren(ctx, strings.TrimSpace(in.PageID), 30)
		if err != nil {
			return mcpErr(err.Error()), nil
		}
		return mcpJSON(children), nil

	default:
		return mcpErr("unknown tool: " + params.Name), nil
	}
}

func mcpText(s string) godeplugin.MCPToolCallResult {
	return godeplugin.MCPToolCallResult{
		Content: []godeplugin.MCPContentBlock{{Type: "text", Text: s}},
	}
}

func mcpJSON(v any) godeplugin.MCPToolCallResult {
	b, _ := json.MarshalIndent(v, "", "  ")
	return mcpText(string(b))
}

func mcpErr(msg string) godeplugin.MCPToolCallResult {
	return godeplugin.MCPToolCallResult{
		IsError: true,
		Content: []godeplugin.MCPContentBlock{{Type: "text", Text: msg}},
	}
}
