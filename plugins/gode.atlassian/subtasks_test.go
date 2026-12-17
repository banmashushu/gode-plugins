package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestJiraParentDocumentRendersEnrichedSubtasksAndRelatedLinks(t *testing.T) {
	var jqlSeen string
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/PROJ-100":
			fields := strings.Split(r.URL.Query().Get("fields"), ",")
			if !slices.Contains(fields, "subtasks") {
				t.Errorf("subtasks field not requested: %v", fields)
			}
			io.WriteString(w, `{
				"key":"PROJ-100",
				"fields":{
					"summary":"用户中心支持多租户权限隔离",
					"issuetype":{"id":"10001","name":"Story"},
					"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},
					"parent":{"key":"PROJ-10","fields":{"summary":"多租户架构改造"}},
					"subtasks":[
						{"key":"PROJ-101","fields":{"summary":"表结构设计","status":{"name":"已完成","statusCategory":{"key":"done"}}}},
						{"key":"PROJ-102","fields":{"summary":"鉴权中间件 | [v2]","status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}}
					]
				}
			}`)
		case "/rest/api/3/issue/PROJ-100/remotelink":
			io.WriteString(w, `[{"object":{"title":"多租户技术方案","url":"https://test.atlassian.net/wiki/spaces/ENG/pages/42/Spec"}}]`)
		case "/rest/api/3/search/jql":
			var req struct{ JQL string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			jqlSeen = req.JQL
			io.WriteString(w, `{
				"issues":[
					{"key":"PROJ-100","fields":{"summary":"self should be ignored"}},
					{"key":"PROJ-101","fields":{"summary":"表结构设计","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"已完成","statusCategory":{"key":"done"}},"assignee":{"displayName":"张三"},"duedate":"2026-12-16"}},
					{"key":"PROJ-102","fields":{"summary":"鉴权中间件 | [v2]","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"assignee":{"displayName":"李四"},"duedate":"2026-12-18","timeestimate":14400}}
				],
				"isLast":true
			}`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: pluginRoot + "jira/PROJ-100"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jqlSeen, "parent = PROJ-100") {
		t.Fatalf("expected child JQL query, got %q", jqlSeen)
	}
	// LinkedItems remains strictly Confluence plans, not subtasks.
	if len(doc.LinkedItems) != 1 || doc.LinkedItems[0].ID != "42" {
		t.Fatalf("subtasks leaked into LinkedItems: %+v", doc.LinkedItems)
	}
	// Details.Related keeps Parent first, followed by subtasks.
	if doc.Details == nil || len(doc.Details.Related) != 3 {
		t.Fatalf("expected parent + 2 subtasks in Details.Related, got %+v", doc.Details)
	}
	if doc.Details.Related[0].ID != "PROJ-10" || !strings.Contains(doc.Details.Related[0].Title, "父任务") {
		t.Errorf("parent should stay first: %+v", doc.Details.Related[0])
	}
	if doc.Details.Related[1].ID != "PROJ-101" || doc.Details.Related[1].DocumentURI != pluginRoot+"jira/PROJ-101" || doc.Details.Related[1].AutoAttachForAI {
		t.Errorf("unexpected first subtask link: %+v", doc.Details.Related[1])
	}
	if doc.Details.Related[2].ID != "PROJ-102" || !strings.Contains(doc.Details.Related[2].Subtitle, "李四") {
		t.Errorf("enriched assignee missing from subtask link: %+v", doc.Details.Related[2])
	}
	for _, want := range []string{
		"## 子任务（1/2 已完成 · 50%）",
		"[PROJ-101](" + pluginRoot + "jira/PROJ-101)",
		"[PROJ-102](" + pluginRoot + "jira/PROJ-102)",
		`鉴权中间件 \| \[v2\]`,
		"✓ 已完成",
		"2026-12-18 · 余 4h",
	} {
		if !strings.Contains(doc.MarkdownBody, want) {
			t.Errorf("missing %q in MarkdownBody:\n%s", want, doc.MarkdownBody)
		}
	}
}

func TestJiraParentDocumentFallsBackToInlineSubtasksWhenJQLFails(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/PROJ-200":
			io.WriteString(w, `{
				"key":"PROJ-200",
				"fields":{
					"summary":"父任务兜底测试",
					"issuetype":{"name":"Task"},
					"status":{"name":"待办","statusCategory":{"key":"new"}},
					"subtasks":[
						{"key":"PROJ-201","fields":{"summary":"子任务一","status":{"name":"已完成","statusCategory":{"key":"done"}}}}
					]
				}
			}`)
		case "/rest/api/3/issue/PROJ-200/remotelink":
			io.WriteString(w, `[{"object":{"title":"PROJ-200 技术方案","url":"https://test.atlassian.net/wiki/spaces/ENG/pages/99/Plan"}}]`)
		case "/rest/api/3/search/jql":
			http.Error(w, "upstream busy", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: pluginRoot + "jira/PROJ-200"})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Details == nil || len(doc.Details.Related) != 1 || doc.Details.Related[0].ID != "PROJ-201" {
		t.Fatalf("fallback subtask missing from Details.Related: %+v", doc.Details)
	}
	if !strings.Contains(doc.MarkdownBody, "## 子任务（1/1 已完成 · 100%）") || !strings.Contains(doc.MarkdownBody, "PROJ-201") {
		t.Fatalf("fallback subtask missing from MarkdownBody:\n%s", doc.MarkdownBody)
	}
}

func TestJiraEpicDocumentLoadsChildIssues(t *testing.T) {
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/PROJ-10":
			io.WriteString(w, `{
				"key":"PROJ-10",
				"fields":{
					"summary":"多租户架构改造",
					"issuetype":{"id":"10000","name":"Epic","hierarchyLevel":1},
					"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}
				}
			}`)
		case "/rest/api/3/issue/PROJ-10/remotelink":
			io.WriteString(w, `[{"object":{"title":"架构技术方案","url":"https://test.atlassian.net/wiki/spaces/ENG/pages/10/RFC"}}]`)
		case "/rest/api/3/search/jql":
			io.WriteString(w, `{
				"issues":[
					{"key":"PROJ-100","fields":{"summary":"权限隔离","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"assignee":{"displayName":"张三"}}},
					{"key":"PROJ-108","fields":{"summary":"导出异步化","issuetype":{"name":"Task"},"status":{"name":"已完成","statusCategory":{"key":"done"}}}}
				],
				"isLast":true
			}`)
		default:
			http.NotFound(w, r)
		}
	}, nil)

	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: pluginRoot + "jira/PROJ-10"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.MarkdownBody, "## 子工单（1/2 已完成 · 50%）") {
		t.Fatalf("missing epic children heading:\n%s", doc.MarkdownBody)
	}
	if doc.Details == nil || len(doc.Details.Related) != 2 || !strings.Contains(doc.Details.Related[0].Title, "Story · PROJ-100") {
		t.Fatalf("unexpected epic related children: %+v", doc.Details)
	}
}

func TestSidebarJiraSubtaskIndicatorAndTreeExpansion(t *testing.T) {
	var requests []struct {
		JQL           string   `json:"jql"`
		NextPageToken string   `json:"nextPageToken"`
		Fields        []string `json:"fields"`
	}
	p := sidebarPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/search/jql" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			JQL           string   `json:"jql"`
			NextPageToken string   `json:"nextPageToken"`
			Fields        []string `json:"fields"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req)

		switch {
		case strings.Contains(req.JQL, "parent = PROJ-100"):
			if req.NextPageToken == "page2" {
				io.WriteString(w, `{
					"issues":[
						{"key":"PROJ-102","fields":{"summary":"鉴权中间件","issuetype":{"name":"Sub-task","subtask":true},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"assignee":{"displayName":"李四"},"timeestimate":7200}}
					],
					"isLast":true
				}`)
				return
			}
			io.WriteString(w, `{
				"issues":[
					{"key":"PROJ-101","fields":{"summary":"表结构设计","issuetype":{"name":"Story"},"status":{"name":"已完成","statusCategory":{"key":"done"}},"assignee":{"displayName":"张三"},"subtasks":[{"key":"PROJ-1011","fields":{"status":{"statusCategory":{"key":"done"}}}}]}}
				],
				"nextPageToken":"page2",
				"isLast":false
			}`)
		default:
			io.WriteString(w, `{
				"issues":[
					{"key":"PROJ-100","fields":{"summary":"父任务","issuetype":{"name":"Story"},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}},"timeestimate":3600,"subtasks":[{"key":"PROJ-101","fields":{"status":{"statusCategory":{"key":"done"}}}},{"key":"PROJ-102","fields":{"status":{"statusCategory":{"key":"indeterminate"}}}}]}},
					{"key":"PROJ-10","fields":{"summary":"架构史诗","issuetype":{"name":"Epic","hierarchyLevel":1},"status":{"name":"进行中","statusCategory":{"key":"indeterminate"}}}},
					{"key":"PROJ-112","fields":{"summary":"叶子缺陷","issuetype":{"name":"Bug"},"status":{"name":"待办","statusCategory":{"key":"new"}}}}
				],
				"isLast":true
			}`)
		}
	}, nil)

	root := querySidebar(t, p, `{"tab":"jira","options":{}}`)
	if len(requests) != 1 || !slices.Contains(requests[0].Fields, "subtasks") {
		t.Fatalf("root sidebar query missing subtasks field: %+v", requests)
	}
	byID := map[string]godeplugin.ViewItem{}
	for _, it := range root.Items {
		byID[it.ID] = it
	}
	if parent := byID["jira:PROJ-100"]; !parent.HasChildren || parent.Card == nil || !strings.Contains(parent.Card.Remaining, "1/2") {
		t.Fatalf("parent card should expose HasChildren and subtask count: %+v", parent)
	}
	if epic := byID["jira:PROJ-10"]; !epic.HasChildren {
		t.Fatalf("epic card should expose HasChildren: %+v", epic)
	}
	if leaf := byID["jira:PROJ-112"]; leaf.HasChildren {
		t.Fatalf("leaf bug should not set HasChildren: %+v", leaf)
	}

	// Expand parent node -> lazy load children with pagination.
	page1 := querySidebar(t, p, `{"tab":"jira","options":{},"parentId":"jira:PROJ-100"}`)
	if page1.NextCursor != "page2" || len(page1.Items) != 1 {
		t.Fatalf("unexpected first child page: %+v", page1)
	}
	child1 := page1.Items[0]
	if child1.Card != nil || child1.Icon != "status" || child1.BadgeTone != "ok" || !child1.HasChildren || child1.DocumentURI != pluginRoot+"jira/PROJ-101" || !strings.Contains(child1.Subtitle, "子任务 1/1") {
		t.Fatalf("unexpected child tree item: %+v", child1)
	}

	page2 := querySidebar(t, p, `{"tab":"jira","options":{},"parentId":"jira:PROJ-100","cursor":"page2"}`)
	if page2.NextCursor != "" || len(page2.Items) != 1 || page2.Items[0].ID != "jira:PROJ-102" || !strings.Contains(page2.Items[0].Subtitle, "余 2h") {
		t.Fatalf("unexpected second child page: %+v", page2)
	}

	if _, err := p.QueryView(t.Context(), godeplugin.ViewQueryParams{Tab: "jira", Options: &godeplugin.ViewOptions{}, ParentID: "jira:invalid"}); err == nil {
		t.Error("expected error for invalid parentId")
	}
	_ = fmt.Sprint(requests)
}
