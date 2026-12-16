// This file belongs to the optional Stage C test overlay. It is not compiled
// into either product. Reuse the frozen host's real installer and UI tester.
package ui

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"gode/internal/plugins"
	gp "gode/pkg/godeplugin"
)

const workbookEditorID = "gode.spreadsheet/workbook"

func stageDRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func workbookGrid(t *testing.T, h *gridArchive, pane int) *gridSource {
	t.Helper()
	pager := h.tab.surface.views[pane].controls.pager
	if pager == nil || pager.sources["cells"] == nil {
		t.Fatal("missing workbook", h.statusMsg)
	}
	g := pager.sources["cells"]
	if !g.ready || g.Problem() != nil {
		t.Fatal(g.Problem(), h.statusMsg)
	}
	return g
}

func workbookValue(t *testing.T, h *gridArchive, pane, row, col int, want string) gp.GridCell {
	t.Helper()
	_, got, ok := workbookGrid(t, h, pane).Cell(row-1, col-1)
	if !ok || got.Value != want {
		t.Fatalf("pane %d row %d column %d: got %+v, want %q", pane, row, col, got, want)
	}
	return got
}

func TestStageDWorkbookUpgrade(t *testing.T) {
	// Let the host's own harness install the previous archive in an empty HOME.
	upgrade := os.Getenv("GODE_TEST_GRID_PLUGIN")
	t.Setenv("GODE_TEST_GRID_PLUGIN", os.Getenv("GODE_TEST_GRID_BASE"))
	original := stageDRead(t, os.Getenv("GODE_TEST_XLSX_SAMPLE"))
	h := newGridArchive(t, "orders.xlsx", original)
	before := h.plugins.mgr.Registry()
	if len(before.MatchEditors(h.path)) != 0 || len(before.MatchEditors("a.csv")) != 1 {
		t.Fatal("expected only the original delimited editor")
	}
	ins := h.plugins.installer
	digest := fmt.Sprintf("%x", sha256.Sum256(stageDRead(t, upgrade)))
	var prompt *plugins.ExtensionApprovalRequired
	_, err := ins.InstallFromURL(t.Context(), upgrade, digest, "", nil, nil)
	if !errors.As(err, &prompt) || prompt.PluginID != "gode.spreadsheet" || prompt.Version != "0.2.0" || prompt.SHA256 != digest ||
		!slices.Equal(prompt.Permissions, []string{gp.PermissionDocumentRead, gp.PermissionDocumentWrite}) {
		t.Fatalf("unexpected approval request: %+v / %v", prompt, err)
	}
	if h.plugins.mgr.Registry().Version != before.Version {
		t.Fatal("upgrade before approval")
	}
	rec, err := ins.InstallFromURL(t.Context(), upgrade, digest, "", prompt.Permissions, nil)
	if err != nil || rec.Version != "0.2.0" || rec.SHA256 != digest || !rec.ExtensionsApproved || !slices.Equal(rec.GrantedPermissions, prompt.Permissions) {
		t.Fatalf("upgrade: %+v / %v", rec, err)
	}
	after := h.plugins.mgr.Registry()
	for name, id := range map[string]string{"a.csv": spreadsheetID, "a.tsv": spreadsheetID, "a.XLSX": workbookEditorID} {
		if m := after.MatchEditors(name); len(m) != 1 || m[0].QualifiedID() != id {
			t.Fatalf("unexpected %s registration: %+v", name, m)
		}
	}
	if len(after.MatchEditors("a.xlsm")) != 0 {
		t.Fatal("macro workbook claimed")
	}
	h.openFilePreview(h.path)
	h.tt.Frame()
	if h.tabs[h.path].surface != nil {
		t.Fatal("implicit handoff during preview")
	}
	if err := h.tt.RightClick("orders.xlsx"); err != nil {
		t.Fatal(err)
	}
	x, y := h.point(t, h.tr("打开方式", "Open With"))
	h.tt.Move(x, y)
	h.tt.Advance(450 * time.Millisecond)
	h.click(t, "工作簿 · gode.spreadsheet")
	h.tab = h.tabs[h.path]
	h.settle(t)
	f := workbookValue(t, h, 0, 2, 5, "=C2*D2")
	if f.Display != "11,820.00" || !workbookValue(t, h, 0, 15, 2, "").ReadOnly || h.tt.HasText("内部") {
		t.Fatal("bad cache, merge or worksheet visibility")
	}
	edit := func(at, text string) {
		t.Helper()
		h.tt.Advance(time.Second)
		x, y := h.point(t, at)
		h.tt.ClickAt(x, y)
		h.tt.ClickAt(x, y)
		h.tt.Command("selectAll")
		h.tt.Type(text)
		h.tt.Key(ui.Cmd, ui.KeyS)
		h.settle(t)
		if h.tab.modified() {
			t.Fatal("save failed", h.statusMsg)
		}
	}
	edit("C2", "137")
	if workbookValue(t, h, 0, 2, 3, "137").Kind != "number" || workbookValue(t, h, 0, 2, 5, "=C2*D2").Display != "" {
		t.Fatal("lost type or stale cache")
	}
	edit("E2", "=C2*D2+100")
	if workbookValue(t, h, 0, 2, 5, "=C2*D2+100").Kind != "formula" {
		t.Fatal("lost formula")
	}
	h.click(t, "汇总")
	h.settle(t)
	h.openInSplit(h.path)
	h.settle(t)
	workbookValue(t, h, 0, 2, 1, "记录数")
	workbookValue(t, h, 1, 2, 3, "137")
	edit("A2", "订单数")
	workbookValue(t, h, 0, 2, 1, "订单数")
	workbookValue(t, h, 1, 2, 1, "000001")
	h.tt.Key(ui.Cmd, ui.KeyZ)
	h.settle(t)
	workbookValue(t, h, 0, 2, 1, "记录数")
	if !h.tab.modified() || !h.tab.surface.state.CanRedo {
		t.Fatal("incorrect history")
	}
	h.tt.Key(ui.Cmd|ui.Shift, ui.KeyZ)
	h.settle(t)
	if h.tab.modified() {
		t.Fatal("redo missed save point")
	}
	// Reopen the saved bytes in a clean installer and plugin process.
	fresh, _ := newGridArchiveWithWorkbook(t, stageDRead(t, h.path), upgrade, true)
	workbookValue(t, fresh, 0, 2, 3, "137")
	if c := workbookValue(t, fresh, 0, 2, 5, "=C2*D2+100"); !c.ReadOnly || c.Display != "" {
		t.Fatal("read-only or cache regression")
	}
	fresh.click(t, "汇总")
	fresh.settle(t)
	workbookValue(t, fresh, 0, 2, 1, "订单数")
}

func newGridArchiveWithWorkbook(t *testing.T, src []byte, pkg string, readOnly bool) (*gridArchive, time.Duration) {
	t.Helper()
	t.Setenv("GODE_TEST_GRID_PLUGIN", pkg)
	h := newGridArchive(t, "book.xlsx", src)
	start := time.Now()
	h.chooseFileEditor(h.path, workbookEditorID, readOnly, "")
	h.tab = h.tabs[h.path]
	h.settle(t)
	return h, time.Since(start)
}

// Use the same fixture styles and workbook relationships with a large,
// sparse replacement worksheet. No third-party workbook reader is required.
func TestStageDWorkbookSparseScroll(t *testing.T) {
	if os.Getenv("GODE_TEST_GRID_PERF") != "1" {
		t.Skip("pass --scroll to include large worksheets")
	}
	data := stageDRead(t, os.Getenv("GODE_TEST_XLSX_SAMPLE"))
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	out := zip.NewWriter(&buf)
	for _, f := range z.File {
		if f.Name != "xl/worksheets/sheet1.xml" {
			if err = out.Copy(f); err != nil {
				t.Fatal(err)
			}
			continue
		}
		w, err := out.Create(f.Name)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(w, `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><dimension ref="A1:CV100000"/><sheetData>`)
		for n := 1; n <= 100000; n++ {
			fmt.Fprintf(w, `<row r="%[1]d"><c r="A%[1]d" t="inlineStr"><is><t>ID%06[1]d</t></is></c><c r="CV%[1]d"><v>%[1]d</v></c></row>`, n)
		}
		fmt.Fprint(w, `</sheetData></worksheet>`)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	for _, delay := range []time.Duration{0, 450 * time.Millisecond} {
		t.Run("clock-"+delay.String(), func(t *testing.T) {
			measureWorkbookScroll(t, buf.Bytes(), delay)
		})
	}
}

// MyGo's tester freezes time until Advance. Keep the same zero-time
// baseline as the CSV test and report the post-transition run separately.
func measureWorkbookScroll(t *testing.T, data []byte, delay time.Duration) {
	h, first := newGridArchiveWithWorkbook(t, data, os.Getenv("GODE_TEST_GRID_PLUGIN"), false)
	if delay != 0 {
		h.tt.Advance(delay)
		h.settle(t)
	}
	workbookValue(t, h, 0, 1, 1, "ID000001")
	g := workbookGrid(t, h, 0)
	x, y := h.point(t, "B3")
	var frame, wall [240]time.Duration
	peak, pending := 0, 0
	for i := range frame {
		prev := g.visible
		start := time.Now()
		h.tt.Scroll(x, y, 29, 117)
		frame[i] = time.Since(start)
		if h.tt.FramePending() {
			pending++
		}
		if len(g.g.reads) > 0 {
			h.wait(t, func() bool { return len(g.g.reads) == 0 })
			h.tt.Frame()
		}
		wall[i] = time.Since(start)
		id, _, ok := g.Cell(g.visible.row, g.visible.col)
		if prev.row >= g.visible.row || !ok || !strings.HasSuffix(id, ":r"+strconv.Itoa(g.visible.row+1)) {
			t.Fatalf("scroll %d: %s %+v", i, id, g.visible)
		}
		peak = max(peak, len(g.pages))
	}
	slices.Sort(frame[:])
	slices.Sort(wall[:])
	if peak > gridCacheLimit || g.g.peak > gridPendingLimit || g.g.started == 0 || g.g.started > 72 || g.visible.col < 40 {
		t.Fatal("inefficient or static grid")
	}
	// Count the wire representation after the timed section. This excludes
	// in-memory object overhead and does not affect the measured frame cost.
	wireBytes := 0
	for _, page := range g.pages {
		data, err := json.Marshal(page.data)
		if err != nil {
			t.Fatal(err)
		}
		wireBytes += len(data)
	}
	t.Logf("XLSX 100k x 100, 240 scrolls, clock +%v, first interactive %v, input p95/max %v/%v, settled p95/max %v/%v, %d requesting redraw", delay, first, frame[227], frame[239], wall[227], wall[239], pending)
	t.Logf("%d queries, %d canceled (%.2f%%), %d cached peak, %d cached JSON bytes at end, %d pending peak", g.g.started, g.g.canceled, float64(g.g.canceled)*100/float64(g.g.started), peak, wireBytes, g.g.peak)
}
