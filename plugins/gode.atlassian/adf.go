package main

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// adfNode represents one node in Atlassian Document Format (ADF) JSON used across
// both Jira Cloud REST API v3 and Confluence Cloud REST API v2.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Marks   []adfMark      `json:"marks,omitempty"`
	Content []adfNode      `json:"content,omitempty"`
}

type adfMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// ADFToMarkdown converts an Atlassian Document Format JSON payload (raw JSON
// object or JSON-encoded string) into clean GitHub Flavored Markdown.
// mediaResolver optionally maps an attachment/media ID or filename to a Gode
// asset URL (e.g. "gode-asset://gode.atlassian/media?...").
func ADFToMarkdown(raw json.RawMessage, mediaResolver func(id, alt string) string) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	// Confluence v2 atlas_doc_format.value is often a JSON string containing the ADF object.
	if strings.HasPrefix(trimmed, `"`) {
		var unquoted string
		if err := json.Unmarshal(raw, &unquoted); err == nil {
			trimmed = strings.TrimSpace(unquoted)
		}
	}
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	var root adfNode
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return trimmed
	}
	var b strings.Builder
	renderADFBlock(&b, root, "", mediaResolver)
	return strings.TrimSpace(b.String())
}

func renderADFBlock(b *strings.Builder, n adfNode, indent string, mediaResolver func(id, alt string) string) {
	switch n.Type {
	case "doc":
		for i, child := range n.Content {
			if i > 0 {
				b.WriteString("\n")
			}
			renderADFBlock(b, child, indent, mediaResolver)
		}
	case "paragraph":
		line := renderADFInlineChildren(n.Content, mediaResolver)
		if strings.TrimSpace(line) != "" {
			b.WriteString(indent)
			b.WriteString(line)
			b.WriteString("\n")
		}
	case "heading":
		lvl := attrInt(n.Attrs, "level", 2)
		if lvl < 1 {
			lvl = 1
		}
		if lvl > 6 {
			lvl = 6
		}
		b.WriteString(indent)
		b.WriteString(strings.Repeat("#", lvl))
		b.WriteString(" ")
		b.WriteString(strings.TrimSpace(renderADFInlineChildren(n.Content, mediaResolver)))
		b.WriteString("\n")
	case "codeBlock":
		lang := attrString(n.Attrs, "language")
		b.WriteString(indent)
		b.WriteString("```")
		b.WriteString(lang)
		b.WriteString("\n")
		for _, ch := range n.Content {
			if ch.Text != "" {
				b.WriteString(ch.Text)
			}
		}
		if !strings.HasSuffix(b.String(), "\n") {
			b.WriteString("\n")
		}
		b.WriteString(indent)
		b.WriteString("```\n")
	case "blockquote":
		var inner strings.Builder
		for _, ch := range n.Content {
			renderADFBlock(&inner, ch, "", mediaResolver)
		}
		for _, line := range strings.Split(strings.TrimRight(inner.String(), "\n"), "\n") {
			b.WriteString(indent)
			b.WriteString("> ")
			b.WriteString(line)
			b.WriteString("\n")
		}
	case "panel":
		panelType := strings.ToLower(attrString(n.Attrs, "panelType"))
		alert := "NOTE"
		switch panelType {
		case "warning":
			alert = "WARNING"
		case "error":
			alert = "CAUTION"
		case "success", "tip":
			alert = "TIP"
		case "note":
			alert = "IMPORTANT"
		}
		var inner strings.Builder
		for _, ch := range n.Content {
			renderADFBlock(&inner, ch, "", mediaResolver)
		}
		b.WriteString(indent)
		fmt.Fprintf(b, "> [!%s]\n", alert)
		for _, line := range strings.Split(strings.TrimRight(inner.String(), "\n"), "\n") {
			b.WriteString(indent)
			b.WriteString("> ")
			b.WriteString(line)
			b.WriteString("\n")
		}
	case "expand", "nestedExpand":
		title := attrString(n.Attrs, "title")
		if title == "" {
			title = "详情"
		}
		b.WriteString(indent)
		fmt.Fprintf(b, "**▸ %s**\n", title)
		for _, ch := range n.Content {
			renderADFBlock(b, ch, indent+"  ", mediaResolver)
		}
	case "bulletList":
		for _, item := range n.Content {
			renderListItem(b, item, indent, "- ", mediaResolver)
		}
	case "orderedList":
		order := attrInt(n.Attrs, "order", 1)
		if order <= 0 {
			order = 1
		}
		for i, item := range n.Content {
			renderListItem(b, item, indent, fmt.Sprintf("%d. ", order+i), mediaResolver)
		}
	case "taskList":
		for _, item := range n.Content {
			if item.Type == "taskList" {
				renderADFBlock(b, item, indent+"  ", mediaResolver)
				continue
			}
			mark := "- [ ] "
			if strings.EqualFold(attrString(item.Attrs, "state"), "DONE") {
				mark = "- [x] "
			}
			b.WriteString(indent)
			b.WriteString(mark)
			b.WriteString(strings.TrimSpace(renderADFInlineChildren(item.Content, mediaResolver)))
			b.WriteString("\n")
		}
	case "rule":
		b.WriteString(indent)
		b.WriteString("---\n")
	case "table":
		renderADFTable(b, n, indent, mediaResolver)
	case "mediaSingle", "mediaGroup":
		for _, ch := range n.Content {
			renderADFMedia(b, ch, indent, mediaResolver)
		}
	case "media":
		renderADFMedia(b, n, indent, mediaResolver)
	default:
		// Graceful fallback for unknown ADF extensions/macros: preserve inner text.
		if len(n.Content) > 0 {
			for _, ch := range n.Content {
				renderADFBlock(b, ch, indent, mediaResolver)
			}
		} else if text := strings.TrimSpace(n.Text); text != "" {
			b.WriteString(indent)
			b.WriteString(text)
			b.WriteString("\n")
		}
	}
}

func renderListItem(b *strings.Builder, item adfNode, indent, prefix string, mediaResolver func(id, alt string) string) {
	if len(item.Content) == 0 {
		return
	}
	for i, ch := range item.Content {
		if i == 0 && ch.Type == "paragraph" {
			b.WriteString(indent)
			b.WriteString(prefix)
			b.WriteString(strings.TrimSpace(renderADFInlineChildren(ch.Content, mediaResolver)))
			b.WriteString("\n")
			continue
		}
		nextIndent := indent + strings.Repeat(" ", len(prefix))
		if i == 0 {
			b.WriteString(indent)
			b.WriteString(prefix)
			b.WriteString("\n")
		}
		renderADFBlock(b, ch, nextIndent, mediaResolver)
	}
}

func renderADFTable(b *strings.Builder, tbl adfNode, indent string, mediaResolver func(id, alt string) string) {
	var rows [][]string
	for _, row := range tbl.Content {
		if row.Type != "tableRow" {
			continue
		}
		var cells []string
		for _, cell := range row.Content {
			var cellBuf strings.Builder
			for ci, ch := range cell.Content {
				if ci > 0 {
					cellBuf.WriteString(" ")
				}
				cellBuf.WriteString(strings.TrimSpace(renderADFInlineChildren(ch.Content, mediaResolver)))
			}
			txt := strings.ReplaceAll(strings.TrimSpace(cellBuf.String()), "\n", "<br>")
			txt = strings.ReplaceAll(txt, "|", `\|`)
			cells = append(cells, txt)
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	if len(rows) == 0 {
		return
	}
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	writeRow := func(r []string) {
		b.WriteString(indent)
		b.WriteString("|")
		for i := 0; i < cols; i++ {
			v := ""
			if i < len(r) {
				v = r[i]
			}
			b.WriteString(" ")
			b.WriteString(v)
			b.WriteString(" |")
		}
		b.WriteString("\n")
	}
	writeRow(rows[0])
	sep := make([]string, cols)
	for i := range sep {
		sep[i] = "---"
	}
	writeRow(sep)
	for _, r := range rows[1:] {
		writeRow(r)
	}
}

func renderADFMedia(b *strings.Builder, n adfNode, indent string, mediaResolver func(id, alt string) string) {
	id := attrString(n.Attrs, "id")
	alt := attrString(n.Attrs, "alt")
	if alt == "" {
		alt = attrString(n.Attrs, "url")
	}
	if alt == "" {
		alt = "attachment"
	}
	resolved := attrString(n.Attrs, "url")
	if mediaResolver != nil {
		if u := mediaResolver(id, alt); u != "" {
			resolved = u
		}
	}
	if resolved == "" {
		b.WriteString(indent)
		fmt.Fprintf(b, "> [附件: %s]\n", alt)
		return
	}
	b.WriteString(indent)
	fmt.Fprintf(b, "![%s](%s)\n", alt, resolved)
}

func renderADFInlineChildren(nodes []adfNode, mediaResolver func(id, alt string) string) string {
	var b strings.Builder
	for _, n := range nodes {
		b.WriteString(renderADFInline(n, mediaResolver))
	}
	return b.String()
}

func renderADFInline(n adfNode, mediaResolver func(id, alt string) string) string {
	switch n.Type {
	case "text":
		return applyADFMarks(n.Text, n.Marks)
	case "hardBreak":
		return "  \n"
	case "mention":
		txt := attrString(n.Attrs, "text")
		if txt == "" {
			txt = "@user"
		}
		return "**" + txt + "**"
	case "emoji":
		if txt := attrString(n.Attrs, "text"); txt != "" {
			return txt
		}
		return attrString(n.Attrs, "shortName")
	case "status":
		txt := strings.ToUpper(attrString(n.Attrs, "text"))
		if txt == "" {
			return ""
		}
		return "`[" + txt + "]`"
	case "date":
		ts := strings.TrimSpace(attrString(n.Attrs, "timestamp"))
		if ms, err := strconv.ParseInt(ts, 10, 64); err == nil && ms > 0 {
			return "`" + time.UnixMilli(ms).UTC().Format("2006-01-02") + "`"
		}
		return "`" + ts + "`"
	case "inlineCard", "blockCard", "embedCard":
		u := attrString(n.Attrs, "url")
		if u == "" {
			return ""
		}
		return fmt.Sprintf("[%s](%s)", u, u)
	case "mediaInline":
		id := attrString(n.Attrs, "id")
		alt := attrString(n.Attrs, "alt")
		if alt == "" {
			alt = "media"
		}
		if mediaResolver != nil {
			if u := mediaResolver(id, alt); u != "" {
				return fmt.Sprintf("[%s](%s)", alt, u)
			}
		}
		return fmt.Sprintf("[%s]", alt)
	default:
		if len(n.Content) > 0 {
			return renderADFInlineChildren(n.Content, mediaResolver)
		}
		return n.Text
	}
}

func applyADFMarks(text string, marks []adfMark) string {
	if text == "" || len(marks) == 0 {
		return text
	}
	var linkHref string
	isCode := false
	isStrong := false
	isEm := false
	isStrike := false
	for _, m := range marks {
		switch m.Type {
		case "code":
			isCode = true
		case "strong":
			isStrong = true
		case "em":
			isEm = true
		case "strike":
			isStrike = true
		case "link":
			linkHref = attrString(m.Attrs, "href")
		}
	}
	out := text
	if isCode {
		if strings.Contains(out, "`") {
			out = "`` " + out + " ``"
		} else {
			out = "`" + out + "`"
		}
	} else {
		if isStrike {
			out = "~~" + out + "~~"
		}
		if isEm {
			out = "*" + out + "*"
		}
		if isStrong {
			out = "**" + out + "**"
		}
	}
	if linkHref != "" {
		out = fmt.Sprintf("[%s](%s)", out, linkHref)
	}
	return out
}

// MarkdownToSimpleADF builds a valid Jira Cloud v3 ADF document from plain text /
// lightweight Markdown (paragraphs with proper hardBreak nodes + fenced code blocks)
// without emitting invalid empty text nodes.
func MarkdownToSimpleADF(text string) map[string]any {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var content []any
	var para []string
	var code []string
	inCode := false
	codeLang := ""

	flushPara := func() {
		if len(para) == 0 {
			return
		}
		var nodes []any
		for i, ln := range para {
			if i > 0 {
				nodes = append(nodes, map[string]any{"type": "hardBreak"})
			}
			if ln != "" {
				nodes = append(nodes, map[string]any{"type": "text", "text": ln})
			}
		}
		para = para[:0]
		if len(nodes) == 0 {
			return
		}
		content = append(content, map[string]any{
			"type":    "paragraph",
			"content": nodes,
		})
	}
	flushCode := func() {
		body := strings.Join(code, "\n")
		code = code[:0]
		lang := codeLang
		codeLang = ""
		if strings.TrimSpace(body) == "" {
			return
		}
		attrs := map[string]any{}
		if lang != "" {
			attrs["language"] = lang
		}
		content = append(content, map[string]any{
			"type":  "codeBlock",
			"attrs": attrs,
			"content": []any{
				map[string]any{"type": "text", "text": body},
			},
		})
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				flushPara()
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			} else {
				flushCode()
				inCode = false
			}
			continue
		}
		if inCode {
			code = append(code, line)
			continue
		}
		if trimmed == "" {
			flushPara()
			continue
		}
		para = append(para, line)
	}
	if inCode {
		flushCode()
	}
	flushPara()
	if len(content) == 0 {
		fallback := strings.TrimSpace(text)
		if fallback == "" {
			fallback = " "
		}
		content = append(content, map[string]any{
			"type":    "paragraph",
			"content": []any{map[string]any{"type": "text", "text": fallback}},
		})
	}
	return map[string]any{
		"type":    "doc",
		"version": 1,
		"content": content,
	}
}

var (
	confluencePageURLRe = regexp.MustCompile(`https?://[^/\s)"'>]+/wiki/(?:spaces/[^/\s]+/pages/|pages/viewpage\.action\?pageId=)(\d+)`)
	jiraIssueURLRe      = regexp.MustCompile(`https?://[^/\s)"'>]+/browse/([A-Z][A-Z0-9]+-\d+)`)
	htmlTagRe           = regexp.MustCompile(`<[^>]+>`)
)

// ExtractConfluencePageIDs extracts unique Confluence Cloud page IDs referenced in text.
func ExtractConfluencePageIDs(text string) []string {
	matches := confluencePageURLRe.FindAllStringSubmatch(text, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		if len(m) >= 2 && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// ParseAtlassianURL maps an Atlassian Cloud URL to a Gode plugin document URI.
func ParseAtlassianURL(rawURL string) (string, bool) {
	if m := jiraIssueURLRe.FindStringSubmatch(rawURL); len(m) >= 2 {
		return "gode-plugin://gode.atlassian/jira/" + m[1], true
	}
	if m := confluencePageURLRe.FindStringSubmatch(rawURL); len(m) >= 2 {
		return "gode-plugin://gode.atlassian/confluence/" + m[1], true
	}
	u, err := url.Parse(rawURL)
	if err == nil {
		if pageID := strings.TrimSpace(u.Query().Get("pageId")); pageID != "" {
			return "gode-plugin://gode.atlassian/confluence/" + pageID, true
		}
	}
	return "", false
}

// StorageHTMLToMarkdown provides a clean fallback for legacy Confluence pages
// stored in XHTML storage format instead of ADF.
func StorageHTMLToMarkdown(xhtml string) string {
	s := strings.ReplaceAll(xhtml, "\r\n", "\n")
	replacements := [][2]string{
		{"</h1>", "\n\n"}, {"</h2>", "\n\n"}, {"</h3>", "\n\n"},
		{"</p>", "\n\n"}, {"<br/>", "\n"}, {"<br />", "\n"}, {"<br>", "\n"},
		{"<li>", "- "}, {"</li>", "\n"},
		{"<h1>", "# "}, {"<h2>", "## "}, {"<h3>", "### "}, {"<h4>", "#### "},
	}
	for _, pair := range replacements {
		s = strings.ReplaceAll(s, pair[0], pair[1])
	}
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

func attrString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func attrInt(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return def
	}
}
