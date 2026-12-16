package xlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestOneShotTypesAndExplicitFormula(t *testing.T) {
	h := openTestBook(t, makeZip(t, fixtureParts()))
	h.view("right")
	q := h.query("left", 0, 0, 12, 8)
	h.apply("left", "entry", "change", map[string]string{"value": "formula"})
	if h.state.CanUndo || h.state.Revision != 0 || findNode(h.views["right"].Root, "entry").Props.Value != "auto" {
		t.Fatal("entry mode applied outside the view")
	}
	for _, bad := range []string{"=SUM(", "B1+C1", "=WEBSERVICE(\"https://example.invalid\")", "=cmd|'x'!A0", "='[file.xlsx]Sheet'!A1", "=B2+"} {
		err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(q, 3, 3, "text", bad)}})
		if err == nil || h.state.Revision != 0 {
			t.Fatalf("accepted malformed or external formula %q", bad)
		}
	}
	f := "=SUM(B2:B3)+Summary!B1"
	h.edit("left", changeCell(q, 3, 3, "text", f))
	if findNode(h.views["left"].Root, "entry").Props.Value != "auto" {
		t.Fatal("one-shot mode remained armed")
	}
	h.edit("left", changeCell(q, 4, 3, "text", f))
	h.apply("left", "entry", "change", map[string]string{"value": "number"})
	h.edit("left", changeCell(q, 5, 3, "text", "27.5"))
	h.apply("left", "entry", "change", map[string]string{"value": "boolean"})
	h.edit("left", changeCell(q, 6, 3, "text", "TRUE"))
	h.apply("left", "entry", "change", map[string]string{"value": "text"})
	h.edit("left", changeCell(q, 1, 1, "number", "00000000000000012345678"))
	out := openTestBook(t, h.save()).query("left", 0, 0, 10, 6)
	for _, tc := range []struct {
		row, col  int
		kind, raw string
	}{
		{4, 4, "formula", f}, {5, 4, "text", f}, {6, 4, "number", "27.5"}, {7, 4, "boolean", "1"}, {2, 2, "text", "00000000000000012345678"},
	} {
		c := out.Rows[tc.row-1].Cells[tc.col-1]
		if c.Kind != tc.kind || c.Value != tc.raw {
			t.Errorf("expected %+v, got %+v", tc, c)
		}
	}
	if c := out.Rows[1].Cells[4]; c.Display != "" || c.Value != "=B2*2" {
		t.Fatalf("stale cached result after edit: %+v", c)
	}
}

func TestWorksheetSwitchHistoryAndStalePages(t *testing.T) {
	h := openTestBook(t, makeZip(t, fixtureParts()))
	h.view("right")
	v := h.views["left"].ViewVersion
	h.apply("left", "sheets", "select", map[string]string{"id": "s23"})
	_, err := h.session.(gp.DataProvider).Query(t.Context(), gp.RangeRequest{SessionID: "book", ViewID: "left", NodeID: "cells", Revision: 0, ViewVersion: v, Rows: 1, Cols: 1})
	if err == nil {
		t.Fatal("accepted stale page")
	}
	p := h.query("left", 0, 0, 6, 4)
	h.edit("left", changeCell(p, 0, 0, "text", "new summary"))
	first := h.state
	h.view("right")
	r := h.query("right", 0, 0, 6, 4)
	h.edit("right", changeCell(r, 1, 1, "number", "83"))
	second := h.state
	h.view("left")
	h.apply("left", "", "undo", nil)
	if h.state.StateID != first.StateID || h.query("left", 0, 0, 1, 1).Rows[0].Cells[0].Value != "new summary" {
		t.Fatal("undo in other split affected wrong sheet")
	}
	h.view("right")
	if h.query("right", 1, 1, 1, 1).Rows[0].Cells[0].Value != "12" {
		t.Fatal("cross view undo missed original cell")
	}
	h.edit("left", changeCell(p, 1, 1, "text", "new branch"))
	if h.state.StateID == second.StateID || h.state.CanRedo {
		t.Fatal("branch reused state or history")
	}
	saved := getParts(t, h.save(), false)
	if saved[firstPart] != fixtureParts()[firstPart] || !strings.Contains(saved[secondPart], "new summary") {
		t.Fatal("wrote unrelated sheet after undo")
	}
	if err := h.session.(gp.ViewDetacher).Detach(t.Context(), gp.DetachRequest{SessionID: "book", ViewID: "left"}); err != nil {
		t.Fatal(err)
	}
	if err := h.send("left", "", "undo", nil); err == nil {
		t.Fatal("detached view usable")
	}
}

func TestSheetReadOnlyStillSwitchesAndProtectsCells(t *testing.T) {
	data := makeZip(t, fixtureParts())
	s, st, err := openBytes(t, data, "read")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(t.Context())
	h := &bookHarness{t, s, st, map[string]gp.ViewResult{}}
	root := h.view("left").Root
	if findNode(root, "entry") != nil || findNode(root, "notice") == nil {
		t.Fatal("read-only UI is editable")
	}
	h.apply("left", "sheets", "select", map[string]string{"id": "s23"})
	p := h.query("left", 0, 0, 3, 4)
	if p.Rows[0].Cells[0].Value != "Summary" || !p.Rows[0].Cells[0].ReadOnly {
		t.Fatal("lost read-only data")
	}
	if err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(p, 0, 0, "text", "x")}}); err == nil {
		t.Fatal("accepted read-only edit")
	}
}

func TestHiddenSheetsAndSpecialRanges(t *testing.T) {
	parts := fixtureParts()
	parts["xl/workbook.xml"] = strings.Replace(parts["xl/workbook.xml"], `sheetId="23"`, `sheetId="23" state="veryHidden"`, 1)
	parts[firstPart] = strings.Replace(parts[firstPart], "<f>B2*2</f>", `<f t="array" ref="E2:E4">B2*2</f>`, 1)
	parts[firstPart] = strings.Replace(parts[firstPart], "<pageMargins", `<dataValidations count="1"><dataValidation type="list" sqref="F4:F8 B7"/></dataValidations><pageMargins`, 1)
	h := openTestBook(t, makeZip(t, parts))
	if len(findNode(h.views["left"].Root, "sheets").Props.Items) != 1 {
		t.Fatal("hidden worksheet exposed")
	}
	if h.send("left", "sheets", "select", map[string]string{"id": "s23"}) == nil {
		t.Fatal("hidden view accepted")
	}
	p := h.query("left", 0, 0, 9, 6)
	for _, idx := range [][2]int{{2, 5}, {3, 5}, {4, 5}, {8, 6}, {7, 2}} {
		if !p.Rows[idx[0]-1].Cells[idx[1]-1].ReadOnly {
			t.Errorf("special cell editable: %v", idx)
		}
	}
	h.edit("left", changeCell(p, 8, 2, "number", "125"))
	got := getParts(t, h.save(), false)
	if got[secondPart] != parts[secondPart] || !strings.Contains(got[firstPart], `<f t="array" ref="E2:E4">B2*2</f>`) {
		t.Fatal("lost hidden sheet or array")
	}
}

func TestEmptyAndPrefixedSheets(t *testing.T) {
	for _, body := range []string{
		`<s:worksheet xmlns:s="` + ns + `"><s:sheetData/></s:worksheet>`,
		`<s:worksheet xmlns:s="` + ns + `"><s:sheetData><s:row r="2" spans="2:2"><s:c s="1" r="B2" /></s:row></s:sheetData></s:worksheet>`,
		`<worksheet xmlns="` + strictNS + `"><sheetData></sheetData></worksheet>`,
	} {
		parts := fixtureParts()
		parts[firstPart] = body
		parts["xl/workbook.xml"] = strings.Replace(parts["xl/workbook.xml"], `<calcPr calcId="124519"/>`, "", 1)
		h := openTestBook(t, makeZip(t, parts))
		p := h.query("left", 0, 0, 6, 8)
		s := "中文_x0041_ _x005F_ & <> \"\r\n end "
		h.edit("left", changeCell(p, 1, 1, "number", "222"), changeCell(p, 3, 2, "formula", "=B2/2"),
			changeCell(p, 1, 0, "text", s), changeCell(p, 0, 1, "text", "first row"), changeCell(p, 1, 3, "text", "second"), changeCell(p, 2, 0, "text", "third"))
		after := openTestBook(t, h.save())
		got := after.query("left", 0, 0, 4, 4)
		if got.Rows[1].Cells[0].Value != s || got.Rows[1].Cells[1].Value != "222" || got.Rows[3].Cells[2].Value != "=B2/2" || got.Rows[1].Cells[3].Value != "second" || got.Rows[0].Cells[1].Value != "first row" {
			t.Fatal("lost insertion in empty or prefixed XML")
		}
	}
}

func TestSheetEndAndSparsePage(t *testing.T) {
	p := fixtureParts()
	p[firstPart] = strings.Replace(p[firstPart], "</sheetData>", `<row r="1048576"><c r="XFD1048576"><v>999</v></c></row></sheetData>`, 1)
	h := openTestBook(t, makeZip(t, p))
	last := h.query("left", 1048575, 16383, 5, 5)
	if len(last.Rows) != 1 || len(last.Columns) != 1 || last.Rows[0].Cells[0].Value != "999" || last.Columns[0].Title != "XFD" {
		t.Fatal("wrong physical limit")
	}
	h.edit("left", changeCell(last, 0, 0, "number", "1"))
	out := getParts(t, h.save(), false)
	if strings.Count(out[firstPart], "<row ") != 6 || !strings.Contains(out[firstPart], `ref='A1:XFD1048576'`) {
		t.Fatal("sheet bounds were not preserved sparsely")
	}
}

func TestDateSystemsAndFormatting(t *testing.T) {
	for _, tc := range []struct {
		s, day string
		epoch  bool
	}{
		{"1", "1900-01-01", false}, {"59", "1900-02-28", false}, {"60", "1900-02-29", false}, {"61", "1900-03-01", false},
		{"0", "1904-01-01", true}, {"45292", "2024-01-01", false}, {"43830", "2024-01-01", true},
	} {
		if got := dateLabel(tc.s, dateOnly, tc.epoch); got != tc.day {
			t.Errorf("date %s: %s", tc.s, got)
		}
		if got, err := parseDate(tc.day, dateOnly, tc.epoch); err != nil || got != tc.s {
			t.Errorf("serial %s: %s %v", tc.day, got, err)
		}
	}
	if dateLabel("45292.5", dateTime, false) != "2024-01-01 12:00:00" {
		t.Fatal("wrong half day")
	}
	for _, tc := range [][3]string{{"1234.567", "#,##0.00", "1,234.57"}, {"12", "000000", "000012"}, {"0.125", "0.00%", "12.50%"}, {"012", "00000", "00012"}, {"1234567890123456789", "0", "1234567890123456789"}} {
		if got := numberLabel(tc[0], tc[1]); got != tc[2] {
			t.Errorf("format %v got %s", tc, got)
		}
	}
}

func TestNewFormulaSyntax(t *testing.T) {
	sheets := map[string]bool{"订单 & 税": true, "o'brien": true}
	for _, s := range []string{"=B2*3", "=SUM(C2:C20)", "=IF(A1>=0,ROUND(A1*1.2,2),0)", "='订单 & 税'!B2+$B$4", "=SUM('O''Brien'!A1:$XFD$1048576)", "=8.2e+07*5%", `=IF(A1<1,"X","""Y""")`} {
		if err := checkFormula(s, sheets); err != nil {
			t.Errorf("invalidated %s", s)
		}
	}
	for _, s := range []string{"", "=", "1+1", "=A1+", "=A1A2", "=XFE1", "=A1048577", "=SUM(,B1)", "=2,3", "=)", "=A1|B1", "=HYPERLINK(\"a\")", "=WEBSERVICE(\"x\")", "=ALERT(1)", "=Unknown.xls!A1", "=[other.xlsx]A1", "=SUM(A1,", "=1/()"} {
		if checkFormula(s, sheets) == nil {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestCalcChainRebuiltOnlyForFormulaChanges(t *testing.T) {
	p := fixtureParts()
	p["xl/calcChain.xml"] = `<calcChain xmlns="` + ns + `"><c r="E2" i="7"/></calcChain>`
	p["xl/_rels/workbook.xml.rels"] = strings.Replace(p["xl/_rels/workbook.xml.rels"], "</Relationships>", `<Relationship Id="calcs" Type="`+relNS+`/calcChain" Target="calcChain.xml"/></Relationships>`, 1)
	p["[Content_Types].xml"] = strings.Replace(p["[Content_Types].xml"], "</Types>", `<Override PartName="/xl/calcChain.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.calcChain+xml"/></Types>`, 1)
	h := openTestBook(t, makeZip(t, p))
	page := h.query("left", 0, 0, 2, 5)
	h.edit("left", changeCell(page, 1, 1, "number", "14"))
	if got := getParts(t, h.save(), false); got["xl/calcChain.xml"] != p["xl/calcChain.xml"] {
		t.Fatal("removed valid calculation order")
	}
	h.edit("left", changeCell(page, 1, 4, "formula", "=B2*4"))
	out := getParts(t, h.save(), false)
	if out["xl/calcChain.xml"] != "" || strings.Contains(out["xl/_rels/workbook.xml.rels"], "calcChain") || strings.Contains(out["[Content_Types].xml"], "calcChain") {
		t.Fatal("left invalid calculation chain")
	}
	openTestBook(t, h.save())
}

func TestUnsafePartsNeverWritable(t *testing.T) {
	for _, name := range []string{"xl/charts/chart1.xml", "xl/pivotTables/pivotTable1.xml", "xl/externalLinks/externalLink1.xml", "_xmlsignatures/sig1.xml"} {
		p := fixtureParts()
		p[name] = "<part/>"
		h := openTestBook(t, makeZip(t, p))
		if findNode(h.views["left"].Root, "notice") == nil || h.session.(gp.FileWriter).Serialize(t.Context(), 0, io.Discard) == nil {
			t.Errorf("unprotected %s", name)
		}
	}
	for _, kind := range []string{"macro", "corrupt", "overflow", "alias", "external", "traversal", "change-chain"} {
		t.Run(kind, func(t *testing.T) {
			p := fixtureParts()
			switch kind {
			case "macro":
				p["xl/vbaProject.bin"] = "macro"
			case "corrupt":
				p[firstPart] = "<worksheet>"
			case "overflow":
				p[firstPart] = strings.Replace(p[firstPart], "E10", "XFE10", 1)
			case "alias":
				p["xl/WORKBOOK.xml"] = p["xl/workbook.xml"]
			case "external":
				p["xl/_rels/workbook.xml.rels"] = strings.Replace(p["xl/_rels/workbook.xml.rels"], "worksheets/orders.xml", "http://invalid.invalid/source", 1)
			case "traversal":
				p["xl/_rels/workbook.xml.rels"] = strings.Replace(p["xl/_rels/workbook.xml.rels"], "worksheets/orders.xml", "../../evil.xml", 1)
			case "change-chain":
				p["xl/_rels/workbook.xml.rels"] = strings.Replace(p["xl/_rels/workbook.xml.rels"], "</Relationships>", `<Relationship Id="x" Type="`+relNS+`/calcChain" Target="worksheets/sheet2.xml"/></Relationships>`, 1)
			}
			s, _, err := openBytes(t, makeZip(t, p), "edit")
			if err == nil || s != nil {
				t.Fatalf("accepted %s", kind)
			}
		})
	}
}

func TestCanceledWritesAndConcurrentRead(t *testing.T) {
	h := openTestBook(t, makeZip(t, fixtureParts()))
	page := h.query("left", 0, 0, 2, 4)
	const workers = 4
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 60 {
				_, err := h.session.(gp.DataProvider).Query(t.Context(), gp.RangeRequest{SessionID: "book", NodeID: "cells", ViewID: "left", ViewVersion: 1, Row: i, Col: j % 8, Rows: 30, Cols: 12})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	body, _ := json.Marshal(gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(page, 1, 1, "number", "555")}})
	if _, err := h.session.Event(ctx, gp.EventRequest{SessionID: "book", NodeID: "cells", ViewID: "left", ViewVersion: 1, Type: "grid.edit", Payload: body}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := h.session.(gp.FileWriter).Serialize(ctx, 0, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if h.query("left", 1, 1, 1, 1).Rows[0].Cells[0].Value != "12" {
		t.Fatal("canceled edit applied")
	}
}

func TestArchiveResourceLimits(t *testing.T) {
	var dst bytes.Buffer
	z := zip.NewWriter(&dst)
	for i := 0; i <= maxParts; i++ {
		if _, err := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("p%d", i), Method: zip.Store}); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	s, _, err := openBytes(t, dst.Bytes(), "edit")
	var rpc *gp.RPCError
	if s != nil || !errors.As(err, &rpc) || rpc.Code != gp.CodeLimit {
		t.Fatalf("unexpected package limit result %v", err)
	}
}

func TestUnusedMacroDefaultAndRealMacro(t *testing.T) {
	p := fixtureParts()
	p["[Content_Types].xml"] = strings.Replace(p["[Content_Types].xml"], "<Default ", `<Default Extension="bin" ContentType="application/vnd.ms-office.vbaProject"/><Default `, 1)
	h := openTestBook(t, makeZip(t, p))
	if !findNode(h.views["left"].Root, "cells").Props.Editable {
		t.Fatal("unused default type blocked valid file")
	}
	p["xl/payload.bin"] = "untrusted"
	if s, _, err := openBytes(t, makeZip(t, p), "edit"); err == nil || s != nil {
		t.Fatal("accepted macro content")
	}
}
