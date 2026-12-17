package xlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
	"github.com/xuri/excelize/v2"
)

type snapshot struct {
	*bytes.Reader
	original []byte
}

func (s snapshot) SHA256() string { return fmt.Sprintf("%x", sha256.Sum256(s.original)) }

func openBytes(t *testing.T, b []byte, mode string) (gp.Session, gp.State, error) {
	t.Helper()
	return (Provider{}).Open(
		t.Context(),
		gp.OpenRequest{
			Mode:       mode,
			Renderer:   "native",
			ProviderID: "workbook",
			SessionID:  "book",
			Source:     &gp.Source{Name: "检查.xlsx", Kind: "bytes", Size: int64(len(b))},
		},
		snapshot{bytes.NewReader(b), b},
	)
}

func buildFixtureXLSX(t *testing.T, mutate func(f *excelize.File)) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	const sheet1 = "订单 & 税"
	const sheet2 = "Summary"
	_ = f.SetSheetName("Sheet1", sheet1)
	_, _ = f.NewSheet(sheet2)

	// Custom zero-padded number style, date style, percentage style
	zeroFmt := "000000"
	zeroStyle, _ := f.NewStyle(&excelize.Style{CustomNumFmt: &zeroFmt})
	dateStyle, _ := f.NewStyle(&excelize.Style{NumFmt: 14})
	pctStyle, _ := f.NewStyle(&excelize.Style{NumFmt: 10})

	_ = f.SetCellStr(sheet1, "A1", "共享名称")
	_ = f.SetCellStr(sheet1, "C1", "未改 & 保留")
	_ = f.MergeCell(sheet1, "A1", "B1")

	_ = f.SetCellStr(sheet1, "A2", "共享名称")
	_ = f.SetCellInt(sheet1, "B2", 12)
	_ = f.SetCellStyle(sheet1, "B2", "B2", zeroStyle)
	_ = f.SetCellFloat(sheet1, "C2", 45292, -1, 64)
	_ = f.SetCellStyle(sheet1, "C2", "C2", dateStyle)
	_ = f.SetCellBool(sheet1, "D2", true)
	_ = f.SetCellFormula(sheet1, "E2", "B2*2")
	_ = f.SetCellFloat(sheet1, "F2", 0.125, -1, 64)
	_ = f.SetCellStyle(sheet1, "F2", "F2", pctStyle)

	_ = f.SetCellInt(sheet1, "B3", 3)
	_ = f.SetCellRichText(sheet1, "C3", []excelize.RichTextRun{
		{Text: "富", Font: &excelize.Font{Bold: true}},
		{Text: "文本"},
	})
	_ = f.SetCellFormula(sheet1, "E10", "SUM(B2:B3)")

	_ = f.SetCellStr(sheet2, "A1", "Summary")
	_ = f.SetCellFormula(sheet2, "B1", "'订单 & 税'!B2")

	if mutate != nil {
		mutate(f)
	}
	var buf bytes.Buffer
	if _, err := f.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type bookHarness struct {
	t       *testing.T
	session gp.Session
	state   gp.State
	views   map[string]gp.ViewResult
}

func openTestBook(t *testing.T, b []byte) *bookHarness {
	t.Helper()
	s, st, err := openBytes(t, b, "edit")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	h := &bookHarness{t, s, st, map[string]gp.ViewResult{}}
	h.view("left")
	return h
}

func (h *bookHarness) view(id string) gp.ViewResult {
	h.t.Helper()
	v, err := h.session.View(h.t.Context(), gp.ViewRequest{SessionID: "book", ViewID: id, Revision: h.state.Revision})
	if err != nil {
		h.t.Fatal(err)
	}
	if err = gp.ValidateView(v); err != nil {
		h.t.Fatal(err)
	}
	h.views[id] = v
	return v
}

func findNode(n *gp.Node, id string) *gp.Node {
	if n == nil || n.ID == id {
		return n
	}
	for i := range n.Children {
		if x := findNode(&n.Children[i], id); x != nil {
			return x
		}
	}
	return nil
}

func (h *bookHarness) query(id string, row, col, n, m int) gp.RangeResult {
	h.t.Helper()
	r := gp.RangeRequest{SessionID: "book", ViewID: id, NodeID: "cells", ViewVersion: h.views[id].ViewVersion, Revision: h.state.Revision, Row: row, Col: col, Rows: n, Cols: m}
	res, err := h.session.(gp.DataProvider).Query(h.t.Context(), r)
	if err != nil {
		h.t.Fatal(err)
	}
	if err = gp.ValidateRangeResult(r, res); err != nil {
		h.t.Fatal(err)
	}
	return res
}

func (h *bookHarness) send(id, node, typ string, payload any) error {
	h.t.Helper()
	var raw []byte
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			h.t.Fatal(err)
		}
	}
	r := gp.EventRequest{SessionID: "book", ViewID: id, NodeID: node, Type: typ, ViewVersion: h.views[id].ViewVersion, BaseRevision: h.state.Revision, Payload: raw}
	res, err := h.session.Event(h.t.Context(), r)
	if err != nil {
		return err
	}
	h.state = res.State
	h.view(id)
	return nil
}

func (h *bookHarness) apply(id, node, typ string, payload any) {
	h.t.Helper()
	if err := h.send(id, node, typ, payload); err != nil {
		h.t.Fatal(err)
	}
}

func (h *bookHarness) save() []byte {
	h.t.Helper()
	var b bytes.Buffer
	if err := h.session.(gp.FileWriter).Serialize(h.t.Context(), h.state.Revision, &b); err != nil {
		h.t.Fatal(err)
	}
	return b.Bytes()
}

func changeCell(p gp.RangeResult, row, col int, kind, value string) gp.GridEdit {
	return gp.GridEdit{RowID: p.Rows[row].ID, ColumnID: p.Columns[col].ID, Kind: kind, Value: value}
}

func (h *bookHarness) edit(id string, edits ...gp.GridEdit) {
	h.t.Helper()
	h.apply(id, "cells", "grid.edit", gp.GridEditPayload{Edits: edits})
}

func TestWorkbookSheetIdentityRawDisplayAndLiveFormulaCalc(t *testing.T) {
	data := buildFixtureXLSX(t, nil)
	h := openTestBook(t, data)
	v := h.views["left"]
	tabs := findNode(v.Root, "sheets")
	if tabs == nil || tabs.Type != "tabs" || len(tabs.Props.Items) != 2 || tabs.Props.Items[0].Title != "订单 & 税" || tabs.Props.Items[1].Title != "Summary" {
		t.Fatalf("missing sheet tabs: %+v", tabs)
	}
	p := h.query("left", 0, 0, 4, 6)
	a, b := p.Rows[0].Cells, p.Rows[1].Cells
	if a[0].Value != "共享名称" || a[0].ReadOnly || !a[1].ReadOnly || a[2].Value != "未改 & 保留" {
		t.Fatalf("merged row: %+v", a)
	}
	if b[1].Value != "12" || b[1].Display != "000012" || b[2].Kind != "date" || b[2].Value != "45292" ||
		b[3].Kind != "boolean" || b[3].Display != "TRUE" || b[4].Value != "=B2*2" || b[4].Kind != "formula" || b[4].Display != "24" || b[5].Display != "12.50%" {
		t.Fatalf("raw/display: %+v", b)
	}
	if cell := p.Rows[2].Cells[2]; cell.Value != "富文本" || !cell.ReadOnly {
		t.Fatalf("rich text: %+v", cell)
	}

	// Edit B2 from 12 to 25 and verify excelize recalculates E2 (=B2*2) to 50 live!
	h.edit("left", changeCell(p, 1, 1, "number", "25"))
	p2 := h.query("left", 0, 0, 4, 6)
	if p2.Rows[1].Cells[1].Value != "25" || p2.Rows[1].Cells[4].Display != "50" {
		t.Fatalf("expected live formula recalculation E2=50, got %+v", p2.Rows[1].Cells[4])
	}

	// Split view switches sheet independently without modifying document revision.
	h.view("right")
	st := h.state
	h.apply("right", "sheets", "select", map[string]string{"id": tabs.Props.Items[1].ID})
	if h.state != st || h.views["right"].ViewVersion != 2 || h.views["left"].ViewVersion != 1 {
		t.Fatal("view leaked across split")
	}
	second := h.query("right", 0, 0, 1, 2)
	if second.Rows[0].Cells[0].Value != "Summary" || second.Rows[0].Cells[1].Display != "25" {
		t.Fatalf("cross-sheet formula did not reflect edit: %+v", second.Rows[0].Cells)
	}
	if err := h.send("right", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(p, 0, 0, "text", "wrong sheet")}}); err == nil {
		t.Fatal("accepted edit targeting wrong sheet")
	}
}

func TestOneShotTypesUndoRedoAndRoundTrip(t *testing.T) {
	original := buildFixtureXLSX(t, nil)
	h := openTestBook(t, original)
	q := h.query("left", 0, 0, 10, 6)

	// Entry mode formula
	h.apply("left", "entry", "change", map[string]string{"value": "formula"})
	for _, bad := range []string{"=SUM(", "B1+C1", "=WEBSERVICE(\"https://example.invalid\")", "=cmd|'x'!A0", "='[file.xlsx]Sheet'!A1"} {
		if err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(q, 3, 3, "text", bad)}}); err == nil {
			t.Fatalf("accepted unsafe or malformed formula %q", bad)
		}
	}
	h.edit("left", changeCell(q, 3, 3, "text", "=SUM(B2:B3)+Summary!B1"))
	if findNode(h.views["left"].Root, "entry").Props.Value != "auto" {
		t.Fatal("one-shot entry mode did not reset to auto")
	}
	// Number, boolean, text with leading zeros, and date edits
	h.apply("left", "entry", "change", map[string]string{"value": "number"})
	h.edit("left", changeCell(q, 5, 3, "text", "27.5"))
	h.apply("left", "entry", "change", map[string]string{"value": "boolean"})
	h.edit("left", changeCell(q, 6, 3, "text", "FALSE"))
	h.apply("left", "entry", "change", map[string]string{"value": "text"})
	h.edit("left", changeCell(q, 1, 1, "number", "000012345"))
	h.edit("left", changeCell(q, 1, 2, "date", "2024-06-15"))

	saved := h.save()
	reopened := openTestBook(t, saved)
	out := reopened.query("left", 0, 0, 10, 6)
	if out.Rows[3].Cells[3].Kind != "formula" || out.Rows[3].Cells[3].Value != "=SUM(B2:B3)+Summary!B1" {
		t.Fatalf("formula round-trip failed: %+v", out.Rows[3].Cells[3])
	}
	if out.Rows[5].Cells[3].Kind != "number" || out.Rows[5].Cells[3].Value != "27.5" {
		t.Fatalf("number round-trip failed: %+v", out.Rows[5].Cells[3])
	}
	if out.Rows[6].Cells[3].Kind != "boolean" || out.Rows[6].Cells[3].Value != "0" || out.Rows[6].Cells[3].Display != "FALSE" {
		t.Fatalf("boolean round-trip failed: %+v", out.Rows[6].Cells[3])
	}
	if out.Rows[1].Cells[1].Kind != "text" || out.Rows[1].Cells[1].Value != "000012345" {
		t.Fatalf("text leading-zero round-trip failed: %+v", out.Rows[1].Cells[1])
	}
	if out.Rows[1].Cells[2].Kind != "date" || out.Rows[1].Cells[2].Value != "45458" {
		t.Fatalf("date round-trip failed: %+v", out.Rows[1].Cells[2])
	}

	// Undo all 5 edits -> byte-for-byte original bytes restored
	for range 5 {
		h.apply("left", "", "undo", nil)
	}
	if h.state.CanUndo || !bytes.Equal(h.save(), original) {
		t.Fatal("undoing all edits did not restore original bytes")
	}
	// Redo all 5 edits -> saved values restored
	for range 5 {
		h.apply("left", "", "redo", nil)
	}
	if h.query("left", 5, 3, 1, 1).Rows[0].Cells[0].Value != "27.5" {
		t.Fatal("redo did not restore edited value")
	}
}

func TestHiddenSheetsProtectedSheetsAndTables(t *testing.T) {
	// Hidden sheet stays hidden from UI tabs and preserved on save.
	hiddenData := buildFixtureXLSX(t, func(f *excelize.File) {
		_ = f.SetSheetVisible("Summary", false)
		_ = f.AddTable("订单 & 税", &excelize.Table{
			Range:     "A5:C8",
			Name:      "Items",
			StyleName: "TableStyleMedium2",
		})
	})
	h := openTestBook(t, hiddenData)
	tabs := findNode(h.views["left"].Root, "sheets")
	if len(tabs.Props.Items) != 1 {
		t.Fatalf("expected 1 visible sheet, got %d", len(tabs.Props.Items))
	}
	q := h.query("left", 4, 0, 4, 3)
	if !q.Rows[0].Cells[0].ReadOnly || q.Rows[1].Cells[0].ReadOnly {
		t.Fatalf("table header should be read-only and body editable: header=%+v body=%+v", q.Rows[0].Cells[0], q.Rows[1].Cells[0])
	}
	h.edit("left", changeCell(q, 1, 1, "number", "45"))
	saved := h.save()
	checkFile, err := excelize.OpenReader(bytes.NewReader(saved))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = checkFile.Close() }()
	if vis, err := checkFile.GetSheetVisible("Summary"); err != nil || vis {
		t.Fatalf("hidden sheet visibility changed: vis=%v err=%v", vis, err)
	}
	if v, _ := checkFile.GetCellValue("订单 & 税", "B6"); v != "45" {
		t.Fatalf("saved table body cell lost: %q", v)
	}

	// Protected sheet opens read-only
	protData := buildFixtureXLSX(t, func(f *excelize.File) {
		_ = f.ProtectSheet("订单 & 税", &excelize.SheetProtectionOptions{Password: "secret"})
	})
	hp := openTestBook(t, protData)
	if findNode(hp.views["left"].Root, "notice") == nil {
		t.Fatal("protected sheet was not opened read-only")
	}
	if hp.session.(gp.FileWriter).Serialize(t.Context(), 0, io.Discard) == nil {
		t.Fatal("read-only protected sheet allowed serialize")
	}
}

func TestReadOnlyModeAndUnsafePartsRejected(t *testing.T) {
	data := buildFixtureXLSX(t, nil)
	s, st, err := openBytes(t, data, "read")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close(t.Context()) }()
	h := &bookHarness{t, s, st, map[string]gp.ViewResult{}}
	root := h.view("left").Root
	if findNode(root, "entry") != nil || findNode(root, "notice") == nil {
		t.Fatal("read-only mode exposed edit controls")
	}

	// Inject vbaProject.bin -> rejected as unsupported
	var macroBuf bytes.Buffer
	zr, _ := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	zw := zip.NewWriter(&macroBuf)
	for _, f := range zr.File {
		_ = zw.Copy(f)
	}
	w, _ := zw.Create("xl/vbaProject.bin")
	_, _ = w.Write([]byte("macro"))
	_ = zw.Close()
	if _, _, err := openBytes(t, macroBuf.Bytes(), "edit"); err == nil {
		t.Fatal("macro workbook should be rejected")
	}
}

func TestDateParsingAndFormulaGuard(t *testing.T) {
	serial, err := parseDateInput("2024-01-01 12:00:00.500", false)
	want := 45292.5 + 0.5/86400.0
	if err != nil || math.Abs(serial-want) > 1e-9 {
		t.Fatalf("unexpected datetime serial: %v (want %v, err=%v)", serial, want, err)
	}
	sheets := map[string]bool{"订单 & 税": true, "o'brien": true}
	for _, okExpr := range []string{"=B2*3", "=SUM(C2:C20)", "=IF(A1>=0,ROUND(A1*1.2,2),0)", "='订单 & 税'!B2+$B$4", "=SUM('O''Brien'!A1:$XFD$1048576)"} {
		if err := checkFormula(okExpr, sheets); err != nil {
			t.Errorf("valid formula rejected %q: %v", okExpr, err)
		}
	}
	for _, badExpr := range []string{"", "=", "1+1", "=HYPERLINK(\"a\")", "=WEBSERVICE(\"x\")", "=[other.xlsx]A1", "=Missing!A1"} {
		if checkFormula(badExpr, sheets) == nil {
			t.Errorf("unsafe/invalid formula accepted %q", badExpr)
		}
	}
}
