package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestAtlassianPluginEndToEndWithMockCloud(t *testing.T) {
	var postedComment bool
	var transitioned bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/rest/api/3/myself":
			_ = json.NewEncoder(w).Encode(map[string]any{"accountId": "u1", "displayName": "Alice"})
		case r.URL.Path == "/rest/api/3/search/jql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issues": []any{
					map[string]any{
						"id":  "100",
						"key": "PROJ-123",
						"fields": map[string]any{
							"summary":   "Refund idempotency guard",
							"issuetype": map[string]any{"name": "Story"},
							"priority":  map[string]any{"name": "High"},
							"status": map[string]any{
								"name":           "In Progress",
								"statusCategory": map[string]any{"key": "indeterminate"},
							},
						},
					},
				},
			})
		case r.URL.Path == "/rest/api/3/issue/PROJ-123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":  "100",
				"key": "PROJ-123",
				"fields": map[string]any{
					"summary": "Refund idempotency guard",
					"description": map[string]any{
						"type": "doc",
						"content": []any{
							map[string]any{
								"type":    "paragraph",
								"content": []any{map[string]any{"type": "text", "text": "Ensure refund handler is idempotent."}},
							},
						},
					},
					"status":    map[string]any{"name": "In Progress", "statusCategory": map[string]any{"key": "indeterminate"}},
					"issuetype": map[string]any{"name": "Story"},
					"priority":  map[string]any{"name": "High"},
				},
			})
		case r.URL.Path == "/rest/api/3/issue/PROJ-123/remotelink":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{
					"id": 1,
					"object": map[string]any{
						"url":   "https://acme.atlassian.net/wiki/spaces/ENG/pages/555666/Design",
						"title": "Refund Design V2",
					},
				},
			})
		case r.URL.Path == "/rest/api/3/issue/PROJ-123/transitions" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"transitions": []any{
					map[string]any{"id": "31", "name": "Done", "to": map[string]any{"name": "Done"}},
				},
			})
		case r.URL.Path == "/rest/api/3/issue/PROJ-123/transitions" && r.Method == http.MethodPost:
			transitioned = true
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/3/issue/PROJ-123/comment" && r.Method == http.MethodPost:
			postedComment = true
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/wiki/api/v2/spaces":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []any{map[string]any{"id": "sp1", "key": "ENG", "name": "Engineering"}},
			})
		case r.URL.Path == "/wiki/api/v2/pages/555666":
			adf := `{"type":"doc","content":[{"type":"heading","attrs":{"level":1},"content":[{"type":"text","text":"Refund Design"}]},{"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"f1","alt":"arch.png"}}]}]}`
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "555666",
				"title": "Refund Design V2",
				"body": map[string]any{
					"atlas_doc_format": map[string]any{"value": adf},
				},
			})
		case r.URL.Path == "/wiki/api/v2/pages/555666/attachments":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []any{
					map[string]any{"id": "att1", "fileId": "f1", "title": "arch.png", "downloadLink": "/download/arch.png"},
				},
			})
		case r.URL.Path == "/wiki/api/v2/pages/555666/children":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case r.URL.Path == "/wiki/download/arch.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("FAKEPNG"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewAtlassianPlugin()
	ctx := context.Background()
	_, err := p.Initialize(ctx, godeplugin.InitParams{
		ProtocolVersion: 1,
		Config:          map[string]string{"siteURL": srv.URL, "email": "alice@acme.com"},
		Secrets:         map[string]string{"apiToken": "tok-123"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. TestConnection.
	tc, err := p.TestConnection(ctx)
	if err != nil || !tc.OK || tc.Account != "Alice" {
		t.Fatalf("TestConnection: (%+v, %v)", tc, err)
	}

	// 2. Jira sidebar query.
	jv, err := p.QueryView(ctx, godeplugin.ViewQueryParams{ViewID: "atlassian.explorer", Tab: "jira"})
	if err != nil || len(jv.Items) != 1 || jv.Items[0].DocumentURI != "gode-plugin://gode.atlassian/jira/PROJ-123" {
		t.Fatalf("QueryView jira: (%+v, %v)", jv, err)
	}

	// 3. Open Jira doc -> auto-discovers linked Confluence page 555666.
	doc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "gode-plugin://gode.atlassian/jira/PROJ-123"})
	if err != nil || len(doc.LinkedItems) != 1 || doc.LinkedItems[0].ID != "555666" {
		t.Fatalf("OpenDocument jira: (%+v, %v)", doc, err)
	}

	// 4. One-click run_task -> attaches BOTH Jira + Confluence page and suggests branch!
	act, err := p.ExecuteAction(ctx, godeplugin.ActionExecuteParams{ActionID: "run_task", Payload: "PROJ-123"})
	if err != nil || act.OpenWorkflowDialog == nil {
		t.Fatalf("ExecuteAction run_task: (%+v, %v)", act, err)
	}
	wf := act.OpenWorkflowDialog
	if wf.SuggestedBranch != "feat/PROJ-123-refund-idempotency-guard" {
		t.Fatalf("unexpected branch: %q", wf.SuggestedBranch)
	}
	if len(wf.Attachments) != 2 || wf.Attachments[0].Kind != "jira_issue" || wf.Attachments[1].Kind != "confluence_doc" {
		t.Fatalf("expected Jira + Confluence attachments, got %+v", wf.Attachments)
	}

	// 5. Open Confluence doc + authenticated asset proxy download.
	cdoc, err := p.OpenDocument(ctx, godeplugin.DocumentOpenParams{URI: "gode-plugin://gode.atlassian/confluence/555666"})
	if err != nil || !strings.Contains(cdoc.MarkdownBody, "gode-asset://gode.atlassian/media") {
		t.Fatalf("OpenDocument confluence: (%+v, %v)", cdoc, err)
	}
	idx := strings.Index(cdoc.MarkdownBody, "gode-asset://")
	end := strings.Index(cdoc.MarkdownBody[idx:], ")")
	assetURI := cdoc.MarkdownBody[idx : idx+end]
	assetRes, err := p.ResolveAsset(ctx, godeplugin.AssetResolveParams{URL: assetURI})
	if err != nil {
		t.Fatalf("ResolveAsset: %v", err)
	}
	rawImg, _ := base64.StdEncoding.DecodeString(assetRes.DataBase64)
	if string(rawImg) != "FAKEPNG" {
		t.Fatalf("unexpected media bytes: %q", string(rawImg))
	}

	// 6. MCP tools (transition + comment).
	tools, _ := p.ListMCPTools(ctx)
	if len(tools) != 7 {
		t.Fatalf("expected 7 MCP tools, got %d", len(tools))
	}
	_, _ = p.CallMCPTool(ctx, godeplugin.MCPToolCallParams{Name: "jira_transition_issue", Arguments: json.RawMessage(`{"key":"PROJ-123","status":"Done"}`)})
	_, _ = p.CallMCPTool(ctx, godeplugin.MCPToolCallParams{Name: "jira_add_comment", Arguments: json.RawMessage(`{"key":"PROJ-123","body":"All tests pass."}`)})
	if !transitioned || !postedComment {
		t.Fatalf("expected MCP write tools to execute: transitioned=%v postedComment=%v", transitioned, postedComment)
	}

	// 7. SSRF protection: ResolveAsset must refuse non-same-origin URLs.
	if _, err := p.ResolveAsset(ctx, godeplugin.AssetResolveParams{URL: "gode-asset://gode.atlassian/media?url=https://evil.example.com/steal.png"}); err == nil {
		t.Fatal("expected ResolveAsset to reject cross-host SSRF URL")
	}

	// 8. /wiki suffix normalization on siteURL.
	clNorm := NewCloudClient("https://acme.atlassian.net/wiki/", "a@b.com", "tok")
	if clNorm.SiteURL != "https://acme.atlassian.net" {
		t.Fatalf("expected /wiki stripped from SiteURL, got %q", clNorm.SiteURL)
	}
}
