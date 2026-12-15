package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Jira can enforce task classification through a workflow validator even
// when the field configuration advertises it as optional. The IDs are local
// fixtures, intentionally different from the IDs on any particular site.
const completionScreen = `{"id":"31","name":"完成工作","to":{"name":"已完成","statusCategory":{"key":"done"}},"hasScreen":true,"fields":{
 "summary":{"name":"摘要","required":true,"schema":{"type":"string","system":"summary"},"operations":["set"]},
 "resolution":{"name":"解决方案","required":true,"schema":{"type":"resolution","system":"resolution"},"operations":["set"],"allowedValues":[{"id":"4","name":"完成"},{"id":"5","name":"重复提交"}]},
 "customfield_77777":{"name":"任务分类","required":false,"schema":{"type":"option-with-child","custom":"com.atlassian.jira.plugin.system.customfieldtypes:cascadingselect"},"operations":["set"],"allowedValues":[
  {"id":"90","value":"开发","children":[{"id":"91","value":"开发&自测"},{"id":"92","value":"其他"}]},
  {"id":"93","value":"测试","children":[{"id":"94","value":"其他"}]},
  {"id":"95","value":"设计"},
  {"id":"96","value":"旧分类","disabled":true}]},
 "duedate":{"name":"截止日期","required":false,"schema":{"type":"date"}},
 "timetracking":{"name":"时间跟踪","required":false,"schema":{"type":"timetracking"}}
}}`
const plainTransition = `{"id":"11","name":"开始","to":{"name":"进行中"}}`

func transitionFixture(t *testing.T, transitions, existing string, post http.HandlerFunc) *AtlassianPlugin {
	t.Helper()
	return testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/ABC-1/transitions":
			if r.URL.Query().Get("expand") != "transitions.fields" {
				t.Errorf("transition screen not requested: %s", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `{"transitions":[%s]}`, transitions)
		case r.Method == "GET" && r.URL.Path == "/rest/api/3/issue/ABC-1":
			fmt.Fprintf(w, `{"key":"ABC-1","fields":{"summary":"现有标题","resolution":null,"customfield_77777":%s}}`, existing)
		case r.Method == "POST" && r.URL.Path == "/rest/api/3/issue/ABC-1/transitions" && post != nil:
			post(w, r)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.Error(w, "unexpected", 400)
		}
	})
}

func showTransition(t *testing.T, p *AtlassianPlugin) *godeplugin.PromptFormSpec {
	t.Helper()
	res, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: "transition", Payload: "ABC-1", DocumentURI: pluginRoot + "jira/ABC-1"})
	if err != nil || res.OpenPromptForm == nil {
		t.Fatalf("no status dialog: %+v, %v", res, err)
	}
	return res.OpenPromptForm
}

func submitForm(t *testing.T, p *AtlassianPlugin, form *godeplugin.PromptFormSpec, values map[string]string) (godeplugin.ActionExecuteResult, error) {
	t.Helper()
	return p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: form.SubmitActionID, Payload: form.Payload, DocumentURI: form.DocumentURI, FormValues: values})
}

func assertCompletionFields(t *testing.T, form *godeplugin.PromptFormSpec) {
	t.Helper()
	if form == nil || len(form.Fields) != 2 {
		t.Fatalf("expected resolution and classification: %+v", form)
	}
	r, c := form.Fields[0], form.Fields[1]
	if r.Key != "resolution" || r.Label != "解决方案" || !slices.Equal(r.Options, []string{"完成", "重复提交"}) || !r.Required || r.Default != "" {
		t.Errorf("resolution field %+v", r)
	}
	if c.Key != "customfield_77777" || c.Label != "任务分类" || !slices.Equal(c.Options, []string{"开发 / 开发&自测", "开发 / 其他", "测试 / 其他", "设计"}) || !c.Required || c.Default != "" {
		t.Errorf("classification field %+v", c)
	}
}

func transitionPost(t *testing.T, expected string, calls *atomic.Int32) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var got, want any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		if err := json.Unmarshal([]byte(expected), &want); err != nil {
			t.Error(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("POST %v, want %v", got, want)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestTransitionCompletionWithCascade(t *testing.T) {
	var count atomic.Int32
	p := transitionFixture(t, completionScreen, "null", transitionPost(t, `{"transition":{"id":"31"},"fields":{"resolution":{"id":"4"},"customfield_77777":{"id":"93","child":{"id":"94"}}}}`, &count))
	f := showTransition(t, p)
	assertCompletionFields(t, f)
	if count.Load() != 0 {
		t.Fatal("displaying form changed issue")
	}
	got, err := submitForm(t, p, f, map[string]string{"resolution": "完成", "customfield_77777": "测试 / 其他"})
	if err != nil || !got.RefreshDocument || !got.RefreshView || got.ToastTone != "ok" || count.Load() != 1 || !slices.Contains(got.InvalidateDocumentPrefixes, pluginRoot+"workload/") {
		t.Fatalf("completion failed %+v / %v", got, err)
	}
}

func TestTransitionRejectsMissingOrInvalidChoices(t *testing.T) {
	p := transitionFixture(t, completionScreen, "null", nil)
	f := showTransition(t, p)
	for _, values := range []map[string]string{
		{"customfield_77777": "设计"},
		{"resolution": "完成"},
		{"resolution": "完成", "customfield_77777": "测试 / 开发&自测"},
		{"resolution": "完成", "customfield_77777": "旧分类"},
		{"resolution": "不存在", "customfield_77777": "设计"},
	} {
		if res, err := submitForm(t, p, f, values); err == nil || res.RefreshDocument {
			t.Errorf("invalid choices accepted: %v %+v %v", values, res, err)
		}
	}
}

func TestTransitionDestinationControlsFields(t *testing.T) {
	var count atomic.Int32
	p := transitionFixture(t, plainTransition+","+completionScreen, "null", transitionPost(t, `{"transition":{"id":"11"}}`, &count))
	f := showTransition(t, p)
	if len(f.Fields) != 1 || f.Fields[0].Key != "transition" || len(f.Fields[0].Options) != 2 {
		t.Fatalf("missing destinations %+v", f)
	}
	res, err := submitForm(t, p, f, map[string]string{"transition": f.Fields[0].Options[1]})
	if err != nil || count.Load() != 0 {
		t.Fatalf("must ask for inputs before a write: %+v %v", res, err)
	}
	assertCompletionFields(t, res.OpenPromptForm)
	res, err = submitForm(t, p, f, map[string]string{"transition": f.Fields[0].Options[0]})
	if err != nil || count.Load() != 1 || !res.RefreshDocument {
		t.Errorf("simple transition failed: %+v %v", res, err)
	}
}

func TestTransitionPreservesExistingClassification(t *testing.T) {
	var count atomic.Int32
	p := transitionFixture(t, completionScreen, `{"id":"90","child":{"id":"92"}}`, transitionPost(t, `{"transition":{"id":"31"},"fields":{"resolution":{"id":"5"}}}`, &count))
	f := showTransition(t, p)
	if len(f.Fields) != 1 || f.Fields[0].Key != "resolution" {
		t.Fatalf("existing category should not be overwritten: %+v", f)
	}
	if _, err := submitForm(t, p, f, map[string]string{"resolution": "重复提交"}); err != nil || count.Load() != 1 {
		t.Fatalf("submit: %v", err)
	}
}

func TestTransitionRejectsStaleScreenAndWrongIssue(t *testing.T) {
	var queries atomic.Int32
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != "GET":
			t.Error("stale form caused a write")
			http.Error(w, "unexpected POST", 400)
		case strings.HasSuffix(r.URL.Path, "/transitions"):
			tr := completionScreen
			if queries.Add(1) > 1 {
				tr = plainTransition
			}
			fmt.Fprintf(w, `{"transitions":[%s]}`, tr)
		default:
			fmt.Fprint(w, `{"fields":{"summary":"保留原值","resolution":null,"customfield_77777":null}}`)
		}
	})
	form := showTransition(t, p)
	values := map[string]string{"resolution": "完成", "customfield_77777": "设计"}
	bad := *form
	bad.DocumentURI = pluginRoot + "jira/ABC-2"
	if _, err := submitForm(t, p, &bad, values); err == nil || queries.Load() != 1 {
		t.Fatalf("wrong issue: %v", err)
	}
	if _, err := submitForm(t, p, form, values); err == nil || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("stale form: %v", err)
	}
}

func TestTransitionMCPRequiresConfirmedFields(t *testing.T) {
	var count atomic.Int32
	p := transitionFixture(t, completionScreen, "null", transitionPost(t, `{"transition":{"id":"31"},"fields":{"resolution":{"id":"4"},"customfield_77777":{"id":"95"}}}`, &count))
	call := func(args string) godeplugin.MCPToolCallResult {
		t.Helper()
		res, err := p.CallMCPTool(t.Context(), godeplugin.MCPToolCallParams{Name: "jira_transition_issue", Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	missing := call(`{"key":"ABC-1","status":"已完成"}`)
	if !missing.IsError || !strings.Contains(missing.Content[0].Text, "customfield_77777") || !strings.Contains(missing.Content[0].Text, "开发 / 开发&自测") || count.Load() != 0 {
		t.Fatalf("missing guidance: %+v", missing)
	}
	extra := call(`{"key":"ABC-1","status":"31","fields":{"resolution":"完成","customfield_77777":"设计","summary":"意外覆盖"}}`)
	if !extra.IsError || count.Load() != 0 {
		t.Fatalf("arbitrary fields must be rejected: %+v", extra)
	}
	good := call(`{"key":"ABC-1","status":"31","fields":{"resolution":"完成","customfield_77777":"设计"}}`)
	if good.IsError || count.Load() != 1 {
		t.Fatalf("leaf-only classification failed: %+v", good)
	}
}

func TestTransitionValidationFeedback(t *testing.T) {
	var count atomic.Int32
	p := transitionFixture(t, completionScreen, "null", func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"errorMessages":["无法完成"],"errors":{"customfield_77777":"任务分类与当前角色不匹配"}}`)
	})
	f := showTransition(t, p)
	res, err := submitForm(t, p, f, map[string]string{"resolution": "完成", "customfield_77777": "开发 / 开发&自测"})
	if count.Load() != 1 || res.RefreshDocument || err == nil || !strings.Contains(err.Error(), "无法完成") || !strings.Contains(err.Error(), "当前角色") || strings.Contains(err.Error(), "errorMessages") {
		t.Fatalf("expected a single failure with readable validation errors: %+v %v", res, err)
	}
}

func TestTransitionDoesNotForceCategoryOnUnrelatedScreen(t *testing.T) {
	tr := `{"id":"71","to":{"name":"处理中"},"fields":{"customfield_88":{"name":"任务分类","required":false,"schema":{"type":"option-with-child"}},"optional":{"allowedValues":["foo","bar"]}}}`
	var count atomic.Int32
	p := transitionFixture(t, tr, "null", transitionPost(t, `{"transition":{"id":"71"}}`, &count))
	f := showTransition(t, p)
	res, err := submitForm(t, p, f, map[string]string{"transition": f.Fields[0].Default})
	if count.Load() != 1 || err != nil || !res.RefreshDocument {
		t.Fatalf("unexpected validation: %+v %v", res, err)
	}
}

func TestJiraParentNavigation(t *testing.T) {
	var parentReads atomic.Int32
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected write %s", r.Method)
		}
		switch r.URL.Path {
		case "/rest/api/3/issue/ABC-1":
			if !slices.Contains(strings.Split(r.URL.Query().Get("fields"), ","), "parent") {
				t.Error("parent not requested")
			}
			fmt.Fprint(w, `{"key":"ABC-1","fields":{"summary":"子任务","parent":{"key":"ABC-9","fields":{"summary":"父事项 [例子](bad)","issuetype":{"name":"故事"}}}}}`)
		case "/rest/api/3/issue/ABC-9":
			parentReads.Add(1)
			fmt.Fprint(w, `{"key":"ABC-9","fields":{"summary":"父事项"}}`)
		case "/rest/api/3/issue/ABC-1/remotelink", "/rest/api/3/issue/ABC-9/remotelink":
			fmt.Fprint(w, `[{"object":{"url":"https://example.atlassian.net/wiki/spaces/P/pages/123/Plan","title":"技术方案"}}]`)
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	open := func(uri string) godeplugin.DocumentView {
		t.Helper()
		d, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: uri})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	doc := open(pluginRoot + "jira/ABC-1")
	if doc.Details == nil || len(doc.Details.Related) != 1 {
		t.Fatalf("parent missing from native details: %+v", doc.Details)
	}
	item := doc.Details.Related[0]
	if item.ID != "ABC-9" || item.DocumentURI != pluginRoot+"jira/ABC-9" || item.SidebarTab != "jira" || item.AutoAttachForAI || !strings.Contains(item.Title, "父任务") || !strings.Contains(item.Subtitle, "父事项") {
		t.Fatalf("bad parent: %+v", item)
	}
	u, err := url.Parse(item.ExternalURL)
	if err != nil || u.Path != "/browse/ABC-9" {
		t.Errorf("parent URL %q", item.ExternalURL)
	}
	if !strings.Contains(doc.MarkdownBody, "]("+item.DocumentURI+")") || strings.Contains(doc.MarkdownBody, "[例子](bad)") || !strings.Contains(doc.MarkdownBody, "父任务") {
		t.Errorf("bad parent link: %s", doc.MarkdownBody)
	}
	if len(doc.LinkedItems) != 1 || doc.LinkedItems[0].ID != "123" || parentReads.Load() != 0 {
		t.Fatalf("unexpected parent preload or AI context: %+v", doc.LinkedItems)
	}
	parent := open(item.DocumentURI)
	if parent.TabTitle != "ABC-9" || parentReads.Load() != 1 || len(parent.Details.Related) > 0 || strings.Contains(parent.MarkdownBody, "父任务") {
		t.Fatalf("parent navigation failed: %+v", parent)
	}
}
