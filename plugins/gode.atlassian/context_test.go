package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func testContextPlugin(t *testing.T, handler http.HandlerFunc) *AtlassianPlugin {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	p := NewAtlassianPlugin()
	p.applyConfig(map[string]string{"siteURL": s.URL, "email": "tester@example.org"}, map[string]string{"apiToken": "fake"})
	return p
}

func TestActionPreviewDoesNotWaitForAtlassian(t *testing.T) {
	var requests atomic.Int32
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(503)
	})
	for _, action := range []string{"run_task", "send_to_ai", "send_doc_to_ai"} {
		key := "ABC-1"
		if action == "send_doc_to_ai" {
			key = "123"
		}
		got, err := p.ExecuteAction(context.Background(), godeplugin.ActionExecuteParams{ActionID: action, Payload: key, DeferContext: true})
		if err != nil || !got.ContextPending || (got.OpenWorkflowDialog == nil && got.InvokeAI == nil) {
			t.Errorf("%s must immediately provide a preview: %+v, %v", action, got, err)
		}
	}
	if requests.Load() != 0 {
		t.Errorf("preview made %d requests", requests.Load())
	}
}

func TestIssueFindsPlanAndReusesOpenDocument(t *testing.T) {
	var reads, pages atomic.Int32
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected write: %s", r.Method)
		}
		switch r.URL.Path {
		case "/rest/api/3/issue/ABC-1":
			reads.Add(1)
			fmt.Fprint(w, `{"key":"ABC-1","fields":{"summary":"退款幂等保护","parent":{"key":"ABC-9"}}}`)
		case "/rest/api/3/issue/ABC-1/remotelink":
			fmt.Fprint(w, "[]")
		case "/wiki/rest/api/search":
			if !strings.Contains(r.URL.Query().Get("cql"), "ABC-9") {
				fmt.Fprint(w, `{"results":[{"content":{"id":"909","title":"ABC-10 无关技术方案"}}]}`)
			} else {
				fmt.Fprint(w, `{"results":[{"content":{"id":"123","title":"ABC-9 退款技术方案"}},{"content":{"id":"908","title":"例会记录"}}]}`)
			}
		case "/wiki/api/v2/pages/123":
			pages.Add(1)
			fmt.Fprint(w, `{"id":"123","title":"ABC-9 退款技术方案","body":{"atlas_doc_format":{"value":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"校验幂等键"}]}]}}}}`)
		default:
			t.Errorf("unnecessary call: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	doc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "gode-plugin://gode.atlassian/jira/ABC-1"})
	if err != nil || len(doc.LinkedItems) != 1 || doc.LinkedItems[0].ID != "123" {
		t.Fatalf("parent plan not found: %+v %v", doc.LinkedItems, err)
	}
	for _, action := range []string{"run_task", "send_to_ai"} {
		res, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: action, Payload: "ABC-1"})
		if err != nil {
			t.Fatal(err)
		}
		var atts []godeplugin.WorkflowAttachmentSpec
		if res.InvokeAI != nil {
			atts = res.InvokeAI.Attachments
		} else {
			atts = res.OpenWorkflowDialog.Attachments
		}
		if len(atts) != 2 || !strings.Contains(atts[1].Content, "校验幂等键") {
			t.Fatalf("missing plan: %+v", atts)
		}
	}
	if reads.Load() != 1 || pages.Load() != 1 {
		t.Errorf("repeated issue/page loads: %d/%d", reads.Load(), pages.Load())
	}
}

func TestNoPlanProducesLocalDraftOnly(t *testing.T) {
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected write %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/rest/api/3/issue/ABC-1":
			fmt.Fprint(w, `{"key":"ABC-1","fields":{"summary":"订单退款幂等校验","description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"重复提交只允许一次退款"}]}]}}}`)
		case "/rest/api/3/issue/ABC-1/remotelink":
			fmt.Fprint(w, "[]")
		case "/wiki/rest/api/search":
			fmt.Fprint(w, `{"results":[]}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL)
		}
	})
	ctx := context.Background()
	doc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "gode-plugin://gode.atlassian/jira/ABC-1"})
	if err != nil || len(doc.LinkedItems) != 1 || !strings.Contains(doc.LinkedItems[0].DocumentURI, "/plan/ABC-1") {
		t.Fatalf("missing local plan: %+v %v", doc.LinkedItems, err)
	}
	draft, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: doc.LinkedItems[0].DocumentURI})
	if err != nil || draft.ExternalURL != "" || !strings.Contains(draft.MarkdownBody, "重复提交只允许一次退款") || !strings.Contains(draft.MarkdownBody, "幂等") {
		t.Fatalf("draft: %+v %v", draft, err)
	}
	r, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "run_task", Payload: "ABC-1"})
	if err != nil || r.OpenWorkflowDialog == nil || len(r.OpenWorkflowDialog.Attachments) != 2 || r.OpenWorkflowDialog.Attachments[1].Kind != "local_plan" || !strings.Contains(r.OpenWorkflowDialog.Prompt, "禁止写入 Confluence") {
		t.Fatalf("draft not safely attached: %+v %v", r, err)
	}
}

func TestProductNotesDoNotSuppressLocalPlan(t *testing.T) {
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/ABC-2":
			fmt.Fprint(w, `{"key":"ABC-2","fields":{"summary":"顾客档案接口"}}`)
		case "/rest/api/3/issue/ABC-2/remotelink":
			fmt.Fprint(w, `[{"object":{"url":"https://example.atlassian.net/wiki/spaces/PM/pages/321","title":"产品需求 PRD"}}]`)
		case "/wiki/rest/api/search":
			fmt.Fprint(w, `{"results":[{"content":{"id":"91","title":"ABC-20 顾客档案接口技术方案"}}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	doc, err := p.OpenDocument(t.Context(), godeplugin.DocumentOpenParams{URI: "gode-plugin://gode.atlassian/jira/ABC-2"})
	if err != nil || len(doc.LinkedItems) != 2 || !strings.HasSuffix(doc.LinkedItems[0].DocumentURI, "/plan/ABC-2") || doc.LinkedItems[1].ID != "321" {
		t.Fatalf("need local plan alongside product notes, not another issue: %+v %v", doc.LinkedItems, err)
	}
}

func TestLinkedPlansLoadInParallelWithStableOrder(t *testing.T) {
	var started atomic.Int32
	ready := make(chan struct{})
	p := testContextPlugin(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/ABC-1":
			fmt.Fprint(w, `{"key":"ABC-1","fields":{"summary":"退款逻辑"}}`)
		case "/rest/api/3/issue/ABC-1/remotelink":
			fmt.Fprint(w, `[{"object":{"url":"https://example.atlassian.net/wiki/spaces/ENG/pages/22","title":"前端方案"}},{"object":{"url":"https://example.atlassian.net/wiki/spaces/ENG/pages/11","title":"后端方案"}}]`)
		case "/wiki/api/v2/pages/22", "/wiki/api/v2/pages/11":
			if started.Add(1) == 2 {
				close(ready)
			}
			select {
			case <-ready:
			case <-r.Context().Done():
				return
			}
			id := strings.TrimPrefix(r.URL.Path, "/wiki/api/v2/pages/")
			fmt.Fprintf(w, `{"id":"%s","title":"%s","body":{"atlas_doc_format":{"value":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"spec"}]}]}}}}`, id, id)
		default:
			t.Errorf("unneeded request %s", r.URL)
		}
	})
	res, err := p.ExecuteAction(t.Context(), godeplugin.ActionExecuteParams{ActionID: "run_task", Payload: "ABC-1"})
	if err != nil {
		t.Fatal(err)
	}
	atts := res.OpenWorkflowDialog.Attachments
	if len(atts) != 3 || !strings.HasSuffix(atts[1].URI, "/22") || !strings.HasSuffix(atts[2].URI, "/11") {
		t.Fatalf("links not loaded in order: %+v", atts)
	}
}
