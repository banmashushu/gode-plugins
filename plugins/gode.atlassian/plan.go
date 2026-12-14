package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const pluginRoot = "gode-plugin://" + pluginID + "/"

// Only reuse recent reads for AI context, never for an explicit document refresh.
// Each client owns its cache, so switching sites or accounts drops the old data.
type contextDocuments struct {
	mu    sync.Mutex
	items []contextDocument
}

type contextDocument struct {
	doc godeplugin.DocumentView
	at  time.Time
}

func (c *contextDocuments) get(uri string) (godeplugin.DocumentView, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.items) - 1; i >= 0; i-- {
		item := c.items[i]
		if item.doc.URI == uri && time.Since(item.at) < 2*time.Minute {
			return item.doc, true
		}
	}
	return godeplugin.DocumentView{}, false
}

func (c *contextDocuments) put(doc godeplugin.DocumentView) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= 12 {
		c.items = c.items[1:]
	}
	c.items = append(c.items, contextDocument{doc, time.Now()})
}

func (c *contextDocuments) clear() {
	c.mu.Lock()
	c.items = nil
	c.mu.Unlock()
}

func (p *AtlassianPlugin) issueContext(ctx context.Context, cl *CloudClient, key string) (godeplugin.DocumentView, error) {
	if doc, ok := cl.documents.get(pluginRoot + "jira/" + key); ok {
		return doc, nil
	}
	return p.openJiraDocument(ctx, cl, key)
}

var issueInTitle = regexp.MustCompile(`[A-Z][A-Z0-9_]*-[0-9]+`)
var designTitle = regexp.MustCompile(`(?i)技术方案|技术设计|设计方案|详细设计|架构设计|开发方案|实现方案|后端方案|前端方案|设计文档|tech(nical)?[ -]?(design|spec|plan)|\bdesign\b|\brfc\b`)

// A CQL text hit alone may just be a meeting note. Require title evidence
// before attaching an automatically discovered page to an AI request.
func planRank(title string, issue JiraIssue) int {
	technical := designTitle.MatchString(title)
	keys := issueInTitle.FindAllString(strings.ToUpper(title), -1)
	for _, key := range keys {
		if key == issue.Key {
			if technical {
				return 5
			}
			if strings.Contains(title, issue.Fields.Summary) && issue.Fields.Summary != "" {
				return 3
			}
		}
		if technical && issue.Fields.Parent != nil && key == issue.Fields.Parent.Key {
			return 4
		}
	}
	if technical && len(keys) == 0 {
		summary := strings.TrimSpace(issue.Fields.Summary)
		if len([]rune(summary)) >= 5 && strings.Contains(strings.ToLower(title), strings.ToLower(summary)) {
			return 2
		}
		if parent := issue.Fields.Parent; parent != nil {
			summary = strings.TrimSpace(parent.Fields.Summary)
			if len([]rune(summary)) >= 5 && strings.Contains(strings.ToLower(title), strings.ToLower(summary)) {
				return 1
			}
		}
	}
	return 0
}

func (p *AtlassianPlugin) findPlans(ctx context.Context, cl *CloudClient, issue JiraIssue) ([]ConfluencePage, bool) {
	p.mu.RLock()
	space := p.spaceKey
	p.mu.RUnlock()
	// Phrase search reduces the number of unrelated, more recently updated hits.
	queries := []string{`"` + issue.Key + `"`}
	if parent := issue.Fields.Parent; parent != nil && parent.Key != "" {
		queries = append(queries, `"`+parent.Key+`"`)
	}
	summary := strings.TrimSpace(issue.Fields.Summary)
	if parent := issue.Fields.Parent; parent != nil && parent.Fields.Summary != "" {
		summary = strings.TrimSpace(parent.Fields.Summary)
	}
	if len([]rune(summary)) >= 5 {
		queries = append(queries, truncateRunes(summary, 80))
	}
	type match struct {
		page ConfluencePage
		rank int
	}
	var found []match
	var mu sync.Mutex
	var wg sync.WaitGroup
	failed := false
	for _, q := range queries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pages, err := cl.SearchConfluence(ctx, q, space, 10)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = true
				return
			}
			for _, page := range pages {
				if rank := planRank(page.Title, issue); rank > 0 {
					found = append(found, match{page, rank})
				}
			}
		}()
	}
	wg.Wait()
	sort.Slice(found, func(i, j int) bool {
		if found[i].rank != found[j].rank {
			return found[i].rank > found[j].rank
		}
		return found[i].page.ID < found[j].page.ID
	})
	var pages []ConfluencePage
	seen := make(map[string]bool)
	for _, m := range found {
		if !seen[m.page.ID] {
			pages = append(pages, m.page)
			seen[m.page.ID] = true
			if len(pages) == 4 {
				break
			}
		}
	}
	return pages, failed
}

func temporaryPlan(doc godeplugin.DocumentView) godeplugin.DocumentView {
	key := doc.TabTitle
	title := trimPrefixKey(doc.Title, key)
	body := doc.MarkdownBody
	// The first paragraph is the plugin's time management toolbar.
	if strings.Contains(body, pluginRoot+"time/") {
		_, body, _ = strings.Cut(body, "\n\n")
	}
	var out strings.Builder
	out.WriteString("> 本地临时方案，依据工单生成。尚未对照源码确认，不会发布到 Confluence。\n\n")
	fmt.Fprintf(&out, "## 目标\n\n[%s](%sjira/%s) %s\n\n%s\n\n", key, pluginRoot, key, title, truncateRunes(body, 4000))
	out.WriteString("## 实施与验证\n\n")
	content := strings.ToLower(title + " " + body)
	switch {
	case strings.Contains(content, "幂等") || strings.Contains(content, "重复") || strings.Contains(content, "重试"):
		out.WriteString("1. 沿请求和重试入口定位首次写入，确认业务唯一键与事务范围。\n2. 在写入处原子判重，重复请求返回首次结果，失败重试不得重复触发外部操作。\n3. 用相同业务键覆盖并发、超时重试和回滚，用不同业务键验证互不影响。\n")
	case strings.Contains(content, "接口") || strings.Contains(content, "api"):
		out.WriteString("1. 从路由、请求结构和调用方核对现有入参与返回约定。\n2. 在服务层实现目标行为，保留旧调用方兼容性，按现有约定处理权限和错误。\n3. 补充成功、无权限、无效输入和依赖超时用例，回归已有调用方。\n")
	case strings.Contains(content, "同步") || strings.Contains(content, "消息"):
		out.WriteString("1. 核对来源、目标字段与事件顺序，明确旧数据如何处理。\n2. 按业务标识更新差异，避免重复投递或旧事件覆盖新状态。\n3. 验证新增、重放、乱序和部分失败，核对源端与目标端结果。\n")
	default:
		fmt.Fprintf(&out, "1. 根据「%s」定位现有入口、调用方和对应测试，记录当前行为与期望差异。\n2. 用失败用例固定目标行为，沿现有实现做最小变更，并保持其他路径兼容。\n3. 对照工单逐项验收，覆盖正常、边界和失败场景，回归相关模块。\n", title)
	}
	if n := len(doc.Comments); n > 0 {
		fmt.Fprintf(&out, "\n## 需核对的最新讨论\n\n%s\n", truncateRunes(doc.Comments[n-1].Markdown, 1000))
	}
	return godeplugin.DocumentView{
		URI: pluginRoot + "plan/" + key, TabTitle: key + " 临时方案", Title: key + " · " + title, KindBadge: "本地临时方案",
		MarkdownBody: out.String(),
		Actions:      []godeplugin.ActionButton{{ID: "refine_plan", Label: "用 AI 细化", Primary: true, Payload: key}, {ID: "refresh", Label: "刷新"}},
	}
}

func (p *AtlassianPlugin) openLocalPlan(ctx context.Context, cl *CloudClient, key string, refresh bool) (godeplugin.DocumentView, error) {
	if !jiraKeyExactRe.MatchString(key) {
		return godeplugin.DocumentView{}, fmt.Errorf("无效的 Jira 工单号")
	}
	if refresh {
		cl.documents.clear()
	}
	doc, err := p.issueContext(ctx, cl, key)
	if err != nil {
		return godeplugin.DocumentView{}, err
	}
	return temporaryPlan(doc), nil
}
