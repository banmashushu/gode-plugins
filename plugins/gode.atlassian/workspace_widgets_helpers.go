package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// truncateUTF8Bytes trims s on UTF-8 rune boundaries so len(out) <= maxBytes.
// Used to satisfy ui.widgets/1 byte limits (512B card title/subtitle, 64B badge).
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…" // 3 bytes
	if maxBytes <= len(ellipsis) {
		n := 0
		for _, r := range s {
			rl := utf8.RuneLen(r)
			if n+rl > maxBytes {
				break
			}
			n += rl
		}
		return s[:n]
	}
	limit := maxBytes - len(ellipsis)
	n := 0
	for _, r := range s {
		rl := utf8.RuneLen(r)
		if n+rl > limit {
			break
		}
		n += rl
	}
	return s[:n] + ellipsis
}

func filterWorkspaceChildren(children []wsIssueSummary, filter, meAccountID string) (filtered []wsIssueSummary, total, openCount, mineCount int) {
	total = len(children)
	for _, ch := range children {
		if !ch.Done {
			openCount++
		}
		if meAccountID != "" && strings.EqualFold(ch.AssigneeID, meAccountID) {
			mineCount++
		}
	}
	switch filter {
	case "open":
		filtered = make([]wsIssueSummary, 0, openCount)
		for _, ch := range children {
			if !ch.Done {
				filtered = append(filtered, ch)
			}
		}
	case "mine":
		filtered = make([]wsIssueSummary, 0, mineCount)
		if meAccountID != "" {
			for _, ch := range children {
				if strings.EqualFold(ch.AssigneeID, meAccountID) {
					filtered = append(filtered, ch)
				}
			}
		}
	default:
		filtered = slices.Clone(children)
	}
	return filtered, total, openCount, mineCount
}

func buildChildrenFilterTabs(active string, total, openCount, mineCount int) godeplugin.Node {
	selected := active
	switch selected {
	case "all", "open", "mine":
	default:
		selected = "all"
	}
	return godeplugin.Node{
		ID:   "children_filter",
		Type: "tabs",
		Props: godeplugin.NodeProps{
			Selected: selected,
			Items: []godeplugin.Option{
				{ID: "all", Title: fmt.Sprintf("全部 (%d)", total)},
				{ID: "open", Title: fmt.Sprintf("未完成 (%d)", openCount)},
				{ID: "mine", Title: fmt.Sprintf("我的 (%d)", mineCount)},
			},
		},
		Events: []string{"select"},
	}
}

func orderWorkspaceComments(comments []wsComment, newestFirst bool) []wsComment {
	out := slices.Clone(comments)
	if newestFirst {
		slices.Reverse(out)
	}
	return out
}

func buildWorkspaceBannerNodes(errMsg, notice, noticeTone string) []godeplugin.Node {
	var nodes []godeplugin.Node
	if errMsg != "" {
		nodes = append(nodes, godeplugin.Node{
			ID:    "err_banner",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{
					ID:    "err",
					Type:  "text",
					Props: godeplugin.NodeProps{Text: errMsg, Tone: "error", Grow: 1},
				},
				{
					ID:     "dismiss_err",
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: "关闭"},
					Events: []string{"activate"},
				},
			},
		})
	}
	if notice != "" {
		nodes = append(nodes, godeplugin.Node{
			ID:    "notice_banner",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{
					ID:    "notice",
					Type:  "text",
					Props: godeplugin.NodeProps{Text: notice, Tone: cmp.Or(jiraNativeTone(noticeTone), "accent"), Grow: 1},
				},
				{
					ID:     "dismiss_notice",
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: "关闭"},
					Events: []string{"activate"},
				},
			},
		})
	}
	return nodes
}

func buildWorkspaceLoadingNode(loading bool, label string) *godeplugin.Node {
	if !loading {
		return nil
	}
	return &godeplugin.Node{
		ID:   "ws_loading",
		Type: "progress",
		Props: godeplugin.NodeProps{
			Progress: &godeplugin.ProgressProps{
				Indeterminate: true,
				Label:         cmp.Or(strings.TrimSpace(label), "正在同步 Jira 数据…"),
			},
		},
	}
}

func sidebarCountBadge(query string, count int) godeplugin.Node {
	text := fmt.Sprintf("%d 条", count)
	if strings.TrimSpace(query) != "" {
		text = fmt.Sprintf("命中 %d 条", count)
	}
	return godeplugin.Node{
		ID:   "sb_count",
		Type: "badge",
		Props: godeplugin.NodeProps{
			Text: text,
			Tone: "muted",
		},
	}
}

func cacheStatusBadge(status string) *godeplugin.Node {
	switch status {
	case "hit":
		return &godeplugin.Node{
			ID:    "swr_badge",
			Type:  "badge",
			Props: godeplugin.NodeProps{Text: "⚡ L3 缓存命中 · 0ms", Tone: "success"},
		}
	case "syncing":
		return &godeplugin.Node{
			ID:    "swr_badge",
			Type:  "badge",
			Props: godeplugin.NodeProps{Text: "↻ 后台同步中", Tone: "accent"},
		}
	case "partial":
		return &godeplugin.Node{
			ID:    "swr_badge",
			Type:  "badge",
			Props: godeplugin.NodeProps{Text: "加载详情中…", Tone: "warning"},
		}
	default:
		return nil
	}
}
