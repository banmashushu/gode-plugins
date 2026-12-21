package main

import (
	"slices"
	"testing"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestFilterWorkspaceChildren(t *testing.T) {
	children := []wsIssueSummary{
		{Key: "PROJ-1", Done: false, AssigneeID: "Acc-Me"},
		{Key: "PROJ-2", Done: true, AssigneeID: "acc-me"},
		{Key: "PROJ-3", Done: false, AssigneeID: "acc-other"},
		{Key: "PROJ-4", Done: true, AssigneeID: ""},
	}

	keysOf := func(items []wsIssueSummary) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Key)
		}
		return out
	}

	t.Run("all and default clone", func(t *testing.T) {
		for _, filter := range []string{"", "all", "unknown"} {
			got, total, openCount, mineCount := filterWorkspaceChildren(children, filter, "acc-me")
			if total != 4 || openCount != 2 || mineCount != 2 {
				t.Fatalf("filter=%q counts=(%d,%d,%d), want (4,2,2)", filter, total, openCount, mineCount)
			}
			wantKeys := []string{"PROJ-1", "PROJ-2", "PROJ-3", "PROJ-4"}
			if !slices.Equal(keysOf(got), wantKeys) {
				t.Fatalf("filter=%q keys=%v, want %v", filter, keysOf(got), wantKeys)
			}
			// Mutating returned slice must not affect original input.
			got[0].Key = "MUTATED"
			if children[0].Key != "PROJ-1" {
				t.Fatalf("filter=%q mutated original slice", filter)
			}
		}
	})

	t.Run("open filter", func(t *testing.T) {
		got, total, openCount, mineCount := filterWorkspaceChildren(children, "open", "acc-me")
		if total != 4 || openCount != 2 || mineCount != 2 {
			t.Fatalf("counts=(%d,%d,%d), want (4,2,2)", total, openCount, mineCount)
		}
		wantKeys := []string{"PROJ-1", "PROJ-3"}
		if !slices.Equal(keysOf(got), wantKeys) {
			t.Fatalf("open keys=%v, want %v", keysOf(got), wantKeys)
		}
	})

	t.Run("mine filter case-insensitive", func(t *testing.T) {
		got, total, openCount, mineCount := filterWorkspaceChildren(children, "mine", "ACC-ME")
		if total != 4 || openCount != 2 || mineCount != 2 {
			t.Fatalf("counts=(%d,%d,%d), want (4,2,2)", total, openCount, mineCount)
		}
		wantKeys := []string{"PROJ-1", "PROJ-2"}
		if !slices.Equal(keysOf(got), wantKeys) {
			t.Fatalf("mine keys=%v, want %v", keysOf(got), wantKeys)
		}
	})

	t.Run("empty meAccountID never matches unassigned", func(t *testing.T) {
		got, total, openCount, mineCount := filterWorkspaceChildren(children, "mine", "")
		if total != 4 || openCount != 2 || mineCount != 0 {
			t.Fatalf("counts=(%d,%d,%d), want (4,2,0)", total, openCount, mineCount)
		}
		if len(got) != 0 {
			t.Fatalf("expected 0 mine children when meAccountID is empty, got %v", keysOf(got))
		}
	})

	t.Run("empty input", func(t *testing.T) {
		got, total, openCount, mineCount := filterWorkspaceChildren(nil, "all", "acc-me")
		if len(got) != 0 || total != 0 || openCount != 0 || mineCount != 0 {
			t.Fatalf("empty input got=(%d,%d,%d,%d), want all 0", len(got), total, openCount, mineCount)
		}
	})
}

func TestBuildChildrenFilterTabs(t *testing.T) {
	cases := []struct {
		active   string
		wantSel  string
		total    int
		open     int
		mine     int
		wantOpts []godeplugin.Option
	}{
		{
			active:  "all",
			wantSel: "all",
			total:   5,
			open:    3,
			mine:    2,
			wantOpts: []godeplugin.Option{
				{ID: "all", Title: "全部 (5)"},
				{ID: "open", Title: "未完成 (3)"},
				{ID: "mine", Title: "我的 (2)"},
			},
		},
		{
			active:  "open",
			wantSel: "open",
			total:   1,
			open:    1,
			mine:    0,
			wantOpts: []godeplugin.Option{
				{ID: "all", Title: "全部 (1)"},
				{ID: "open", Title: "未完成 (1)"},
				{ID: "mine", Title: "我的 (0)"},
			},
		},
		{
			active:  "mine",
			wantSel: "mine",
			total:   0,
			open:    0,
			mine:    0,
			wantOpts: []godeplugin.Option{
				{ID: "all", Title: "全部 (0)"},
				{ID: "open", Title: "未完成 (0)"},
				{ID: "mine", Title: "我的 (0)"},
			},
		},
		{
			active:  "",
			wantSel: "all",
			total:   2,
			open:    1,
			mine:    1,
			wantOpts: []godeplugin.Option{
				{ID: "all", Title: "全部 (2)"},
				{ID: "open", Title: "未完成 (1)"},
				{ID: "mine", Title: "我的 (1)"},
			},
		},
		{
			active:  "bogus",
			wantSel: "all",
			total:   2,
			open:    1,
			mine:    1,
			wantOpts: []godeplugin.Option{
				{ID: "all", Title: "全部 (2)"},
				{ID: "open", Title: "未完成 (1)"},
				{ID: "mine", Title: "我的 (1)"},
			},
		},
	}

	for _, tc := range cases {
		node := buildChildrenFilterTabs(tc.active, tc.total, tc.open, tc.mine)
		if node.ID != "children_filter" || node.Type != "tabs" {
			t.Fatalf("active=%q got ID=%q Type=%q", tc.active, node.ID, node.Type)
		}
		if node.Props.Selected != tc.wantSel {
			t.Fatalf("active=%q Selected=%q, want %q", tc.active, node.Props.Selected, tc.wantSel)
		}
		if !slices.Equal(node.Events, []string{"select"}) {
			t.Fatalf("active=%q Events=%v, want [select]", tc.active, node.Events)
		}
		if !slices.Equal(node.Props.Items, tc.wantOpts) {
			t.Fatalf("active=%q Items=%+v, want %+v", tc.active, node.Props.Items, tc.wantOpts)
		}
	}
}

func TestOrderWorkspaceComments(t *testing.T) {
	orig := []wsComment{
		{ID: "1", Author: "Alice", Body: "first"},
		{ID: "2", Author: "Bob", Body: "second"},
		{ID: "3", Author: "Carol", Body: "third"},
	}

	asc := orderWorkspaceComments(orig, false)
	if !slices.Equal(asc, orig) {
		t.Fatalf("newestFirst=false got %+v, want %+v", asc, orig)
	}
	asc[0].Body = "mutated"
	if orig[0].Body != "first" {
		t.Fatal("newestFirst=false did not clone slice")
	}

	desc := orderWorkspaceComments(orig, true)
	wantDesc := []wsComment{orig[2], orig[1], orig[0]}
	if !slices.Equal(desc, wantDesc) {
		t.Fatalf("newestFirst=true got %+v, want %+v", desc, wantDesc)
	}
	if orig[0].ID != "1" || orig[2].ID != "3" {
		t.Fatal("newestFirst=true mutated original slice")
	}

	if got := orderWorkspaceComments(nil, true); got != nil {
		t.Fatalf("expected nil for nil input, got %+v", got)
	}
	if got := orderWorkspaceComments([]wsComment{}, true); len(got) != 0 {
		t.Fatalf("expected empty for empty input, got %+v", got)
	}
}

func TestBuildWorkspaceBannerNodes(t *testing.T) {
	if nodes := buildWorkspaceBannerNodes("", "", ""); len(nodes) != 0 {
		t.Fatalf("expected no banners when empty, got %d", len(nodes))
	}

	t.Run("error and notice banners", func(t *testing.T) {
		nodes := buildWorkspaceBannerNodes("同步失败", "已更新状态", "ok")
		if len(nodes) != 2 {
			t.Fatalf("got %d banners, want 2", len(nodes))
		}

		errBanner := nodes[0]
		if errBanner.ID != "err_banner" || errBanner.Type != "row" || errBanner.Props.Gap != 6 {
			t.Fatalf("unexpected err_banner: %+v", errBanner)
		}
		if len(errBanner.Children) != 2 {
			t.Fatalf("err_banner children=%d, want 2", len(errBanner.Children))
		}
		if errBanner.Children[0].ID != "err" || errBanner.Children[0].Type != "text" ||
			errBanner.Children[0].Props.Text != "同步失败" || errBanner.Children[0].Props.Tone != "error" ||
			errBanner.Children[0].Props.Grow != 1 {
			t.Fatalf("unexpected err text node: %+v", errBanner.Children[0])
		}
		if errBanner.Children[1].ID != "dismiss_err" || errBanner.Children[1].Type != "button" ||
			errBanner.Children[1].Props.Text != "关闭" || !slices.Equal(errBanner.Children[1].Events, []string{"activate"}) {
			t.Fatalf("unexpected dismiss_err button: %+v", errBanner.Children[1])
		}

		noticeBanner := nodes[1]
		if noticeBanner.ID != "notice_banner" || noticeBanner.Type != "row" || noticeBanner.Props.Gap != 6 {
			t.Fatalf("unexpected notice_banner: %+v", noticeBanner)
		}
		if len(noticeBanner.Children) != 2 {
			t.Fatalf("notice_banner children=%d, want 2", len(noticeBanner.Children))
		}
		if noticeBanner.Children[0].ID != "notice" || noticeBanner.Children[0].Type != "text" ||
			noticeBanner.Children[0].Props.Text != "已更新状态" || noticeBanner.Children[0].Props.Tone != "success" ||
			noticeBanner.Children[0].Props.Grow != 1 {
			t.Fatalf("unexpected notice text node: %+v", noticeBanner.Children[0])
		}
		if noticeBanner.Children[1].ID != "dismiss_notice" || noticeBanner.Children[1].Type != "button" ||
			noticeBanner.Children[1].Props.Text != "关闭" || !slices.Equal(noticeBanner.Children[1].Events, []string{"activate"}) {
			t.Fatalf("unexpected dismiss_notice button: %+v", noticeBanner.Children[1])
		}
	})

	t.Run("notice tone fallback", func(t *testing.T) {
		toneCases := map[string]string{
			"":        "accent",
			"unknown": "accent",
			"ok":      "success",
			"warn":    "warning",
			"danger":  "error",
			"muted":   "muted",
		}
		for in, want := range toneCases {
			nodes := buildWorkspaceBannerNodes("", "提示信息", in)
			if len(nodes) != 1 {
				t.Fatalf("tone=%q got %d nodes, want 1", in, len(nodes))
			}
			if got := nodes[0].Children[0].Props.Tone; got != want {
				t.Fatalf("tone=%q got %q, want %q", in, got, want)
			}
		}
	})
}

func TestBuildWorkspaceLoadingNode(t *testing.T) {
	if n := buildWorkspaceLoadingNode(false, "正在加载"); n != nil {
		t.Fatalf("expected nil when loading=false, got %+v", n)
	}

	def := buildWorkspaceLoadingNode(true, "   ")
	if def == nil {
		t.Fatal("expected non-nil loading node")
	}
	if def.ID != "ws_loading" || def.Type != "progress" {
		t.Fatalf("unexpected loading node header: %+v", def)
	}
	if def.Props.Progress == nil || !def.Props.Progress.Indeterminate || def.Props.Progress.Value != nil {
		t.Fatalf("expected indeterminate progress without value: %+v", def.Props.Progress)
	}
	if def.Props.Progress.Label != "正在同步 Jira 数据…" {
		t.Fatalf("default label=%q, want %q", def.Props.Progress.Label, "正在同步 Jira 数据…")
	}

	custom := buildWorkspaceLoadingNode(true, "  正在刷新工单… ")
	if custom == nil || custom.Props.Progress == nil || custom.Props.Progress.Label != "正在刷新工单…" {
		t.Fatalf("custom label node=%+v", custom)
	}
}

func TestSidebarCountBadge(t *testing.T) {
	noQuery := sidebarCountBadge("   ", 12)
	if noQuery.ID != "sb_count" || noQuery.Type != "badge" || noQuery.Props.Tone != "muted" || noQuery.Props.Text != "12 条" {
		t.Fatalf("unexpected badge without query: %+v", noQuery)
	}

	withQuery := sidebarCountBadge("PROJ-10", 3)
	if withQuery.ID != "sb_count" || withQuery.Type != "badge" || withQuery.Props.Tone != "muted" || withQuery.Props.Text != "命中 3 条" {
		t.Fatalf("unexpected badge with query: %+v", withQuery)
	}
}

func TestWorkspaceWidgetsHelpersValidateSurfaceView(t *testing.T) {
	children := make([]godeplugin.Node, 0, 6)
	children = append(children, sidebarCountBadge("PROJ", 4))
	if loading := buildWorkspaceLoadingNode(true, ""); loading != nil {
		children = append(children, *loading)
	}
	children = append(children, buildWorkspaceBannerNodes("网络超时", "已刷新工单列表", "ok")...)
	children = append(children, buildChildrenFilterTabs("open", 10, 6, 3))

	view := godeplugin.ViewResult{
		Revision:    1,
		ViewVersion: 1,
		Root: &godeplugin.Node{
			ID:       "workspace_helpers_root",
			Type:     "column",
			Props:    godeplugin.NodeProps{Padding: 10, Gap: 8},
			Children: children,
		},
	}

	caps := []string{godeplugin.CapabilityNative, godeplugin.CapabilityWidgets}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(view, "native", caps); err != nil {
		t.Fatalf("ValidateSurfaceViewWithCapabilities(%v) failed: %v", caps, err)
	}

	// Also verify no-query badge and default notice tone variant.
	viewAlt := godeplugin.ViewResult{
		Revision:    2,
		ViewVersion: 2,
		Root: &godeplugin.Node{
			ID:   "workspace_helpers_alt",
			Type: "column",
			Children: append(
				[]godeplugin.Node{
					sidebarCountBadge("", 0),
					*buildWorkspaceLoadingNode(true, "拉取子任务…"),
					buildChildrenFilterTabs("invalid", 0, 0, 0),
				},
				buildWorkspaceBannerNodes("", "完成同步", "")...,
			),
		},
	}
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(viewAlt, "native", caps); err != nil {
		t.Fatalf("ValidateSurfaceViewWithCapabilities(alt, %v) failed: %v", caps, err)
	}

	// Without ui.widgets/1, widget nodes (badge/progress) must be rejected.
	if err := godeplugin.ValidateSurfaceViewWithCapabilities(view, "native", []string{godeplugin.CapabilityNative}); err == nil {
		t.Fatal("expected ValidateSurfaceViewWithCapabilities without ui.widgets/1 to fail")
	}
}
