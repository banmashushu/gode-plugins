package main

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// One state per authenticated CloudClient. Option lists are learned from actual
// responses so no administrator or directory-read scopes are needed.
type sidebarState struct {
	mu      sync.Mutex
	choices map[string][]godeplugin.ViewFilter
	prefs   sidebarPrefs
	spaces  []sidebarRef
	links   []issuePages
	myKeys  []string
	key     string
}

func (s *sidebarState) learn(field, id, label string) {
	if id == "" || label == "" {
		return
	}
	if s.choices == nil {
		s.choices = make(map[string][]godeplugin.ViewFilter)
	}
	list := s.choices[field]
	for i, o := range list {
		if o.ID == id {
			list[i].Label = label
			return
		}
	}
	if len(list) < 120 {
		s.choices[field] = append(list, godeplugin.ViewFilter{ID: id, Label: label})
	}
}

// Older saved views used translated names, which Jira may return for display
// but not accept in JQL. Resolve known labels only within this site's cache.
// Preserve manually entered values, multi-select and the original saved view.
func (s *sidebarState) jiraOptions(o *godeplugin.ViewOptions) *godeplugin.ViewOptions {
	if o == nil || len(o.Facets) == 0 {
		return o
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := *o
	out.Facets = maps.Clone(o.Facets)
	for _, field := range []string{"issuetype", "status", "priority"} {
		if len(o.Facets[field]) == 0 {
			continue
		}
		var ids []string
		for _, v := range o.Facets[field] {
			options := s.choices[field]
			if slices.ContainsFunc(options, func(opt godeplugin.ViewFilter) bool { return opt.ID == v }) {
				ids = append(ids, v)
				continue
			}
			before := len(ids)
			for _, opt := range options {
				if opt.Label == v {
					ids = append(ids, opt.ID)
				}
			}
			if len(ids) == before {
				ids = append(ids, v)
			}
		}
		out.Facets[field] = ids
	}
	return &out
}

func (s *sidebarState) jiraControls(issues []JiraIssue) *godeplugin.ViewControls {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.learn("assignee", "$me", "我")
	s.learn("assignee", "$empty", "未分配")
	for _, t := range issues {
		f := t.Fields
		s.learn("status", cmp.Or(f.Status.ID, f.Status.Name), f.Status.Name)
		s.learn("issuetype", cmp.Or(f.IssueType.ID, f.IssueType.Name), f.IssueType.Name)
		if f.Priority != nil {
			s.learn("priority", cmp.Or(f.Priority.ID, f.Priority.Name), f.Priority.Name)
		}
		if project, _, ok := strings.Cut(t.Key, "-"); ok {
			s.learn("project", project, project)
		}
		if f.Assignee != nil {
			s.learn("assignee", f.Assignee.AccountID, f.Assignee.DisplayName)
		}
	}
	c := &godeplugin.ViewControls{Menu: true, Sorts: jiraSorts, Saved: slices.Clone(s.prefs.Saved), SaveAction: "sidebar.save", DeleteAction: "sidebar.delete"}
	for _, f := range []struct{ id, label, hint string }{
		{"status", "状态", "状态名称"}, {"issuetype", "类型", "工单类型"}, {"priority", "优先级", "优先级名称"},
		{"project", "项目", "项目 Key"}, {"assignee", "经办人", "Atlassian 账号 ID"},
	} {
		c.Fields = append(c.Fields, godeplugin.ViewField{ID: f.id, Label: f.label, Placeholder: f.hint, Options: slices.Clone(s.choices[f.id])})
	}
	c.Fields = append(c.Fields, godeplugin.ViewField{ID: "due", Label: "截止时间", DateRange: true, Options: []godeplugin.ViewFilter{
		{ID: "late", Label: "已逾期"}, {ID: "today", Label: "今天"}, {ID: "week", Label: "本周"}, {ID: "next", Label: "下周"},
	}})
	return c
}
