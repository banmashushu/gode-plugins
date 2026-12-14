package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestADFToMarkdownRichDocument(t *testing.T) {
	raw := json.RawMessage(`{
		"type": "doc",
		"version": 1,
		"content": [
			{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"设计方案"}]},
			{"type":"paragraph","content":[
				{"type":"text","text":"请参考 "},
				{"type":"text","text":"internal/order/refund.go:84","marks":[{"type":"code"}]},
				{"type":"text","text":" 和 "},
				{"type":"text","text":"接口规范","marks":[{"type":"strong"},{"type":"link","attrs":{"href":"https://acme.atlassian.net/wiki/spaces/ENG/pages/123456"}}]}
			]},
			{"type":"panel","attrs":{"panelType":"warning"},"content":[
				{"type":"paragraph","content":[{"type":"text","text":"注意并发幂等锁"}]}
			]},
			{"type":"codeBlock","attrs":{"language":"go"},"content":[
				{"type":"text","text":"func Refund() error { return nil }"}
			]},
			{"type":"taskList","content":[
				{"type":"taskItem","attrs":{"state":"DONE"},"content":[{"type":"text","text":"完成表结构"}]},
				{"type":"taskItem","attrs":{"state":"TODO"},"content":[{"type":"text","text":"补全单测"}]}
			]},
			{"type":"table","content":[
				{"type":"tableRow","content":[
					{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"字段"}]}]},
					{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"说明"}]}]}
				]},
				{"type":"tableRow","content":[
					{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"idempotency_key"}]}]},
					{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"唯一幂等键"}]}]}
				]}
			]},
			{"type":"mediaSingle","content":[
				{"type":"media","attrs":{"id":"att-99","alt":"flow.png"}}
			]}
		]
	}`)

	md := ADFToMarkdown(raw, func(id, alt string) string {
		return "gode-asset://gode.atlassian/media?id=" + id
	})

	checks := []string{
		"## 设计方案",
		"`internal/order/refund.go:84`",
		"[**接口规范**](https://acme.atlassian.net/wiki/spaces/ENG/pages/123456)",
		"> [!WARNING]",
		"> 注意并发幂等锁",
		"```go\nfunc Refund() error { return nil }\n```",
		"- [x] 完成表结构",
		"- [ ] 补全单测",
		"| 字段 | 说明 |",
		"| idempotency_key | 唯一幂等键 |",
		"![flow.png](gode-asset://gode.atlassian/media?id=att-99)",
	}
	for _, want := range checks {
		if !strings.Contains(md, want) {
			t.Errorf("expected markdown to contain %q, got:\n%s", want, md)
		}
	}

	pageIDs := ExtractConfluencePageIDs(md)
	if len(pageIDs) != 1 || pageIDs[0] != "123456" {
		t.Fatalf("ExtractConfluencePageIDs: got %v", pageIDs)
	}
}

func TestMarkdownToSimpleADFAndParseURL(t *testing.T) {
	adf := MarkdownToSimpleADF("修复完成。\n\n```go\ngo test ./...\n```")
	b, err := json.Marshal(adf)
	if err != nil {
		t.Fatal(err)
	}
	roundtrip := ADFToMarkdown(b, nil)
	if !strings.Contains(roundtrip, "修复完成。") || !strings.Contains(roundtrip, "go test ./...") {
		t.Fatalf("roundtrip mismatch: %s", roundtrip)
	}

	if u, ok := ParseAtlassianURL("https://acme.atlassian.net/browse/PROJ-88"); !ok || u != "gode-plugin://gode.atlassian/jira/PROJ-88" {
		t.Fatalf("ParseAtlassianURL jira failed: (%q, %v)", u, ok)
	}
	if u, ok := ParseAtlassianURL("https://acme.atlassian.net/wiki/spaces/ENG/pages/998877/Design"); !ok || u != "gode-plugin://gode.atlassian/confluence/998877" {
		t.Fatalf("ParseAtlassianURL confluence failed: (%q, %v)", u, ok)
	}
}
