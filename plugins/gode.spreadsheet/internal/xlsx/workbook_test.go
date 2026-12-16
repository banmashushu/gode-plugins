package xlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const (
	ns         = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	relNS      = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	packageNS  = "http://schemas.openxmlformats.org/package/2006/relationships"
	typesNS    = "http://schemas.openxmlformats.org/package/2006/content-types"
	firstPart  = "xl/worksheets/orders.xml"
	secondPart = "xl/worksheets/sheet2.xml"
)

type snapshot struct {
	*bytes.Reader
	original []byte
}

func (s snapshot) SHA256() string { return fmt.Sprintf("%x", sha256.Sum256(s.original)) }
func openBytes(t *testing.T, b []byte, mode string) (gp.Session, gp.State, error) {
	t.Helper()
	return (Provider{}).Open(t.Context(), gp.OpenRequest{Mode: mode, Renderer: "native", ProviderID: "workbook", SessionID: "book", Source: &gp.Source{Name: "检查.xlsx", Kind: "bytes", Size: int64(len(b))}}, snapshot{bytes.NewReader(b), b})
}

func fixtureParts() map[string]string {
	return map[string]string{
		"[Content_Types].xml":        `<Types xmlns="` + typesNS + `"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/orders.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/><Override PartName="/xl/worksheets/sheet2.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/><Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/></Types>`,
		"_rels/.rels":                `<Relationships xmlns="` + packageNS + `"><Relationship Id="rId1" Type="` + relNS + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml":            `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="` + ns + `" xmlns:r="` + relNS + `"><bookViews><workbookView activeTab="0"/></bookViews><sheets><sheet name="订单 &amp; 税" sheetId="7" r:id="a"/><sheet name="Summary" sheetId="23" r:id="b"/></sheets><definedNames><definedName name="Orders">'订单 &amp; 税'!$B$2:$B$3</definedName></definedNames><calcPr calcId="124519"/></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="` + packageNS + `"><Relationship Id="b" Type="` + relNS + `/worksheet" Target="/xl/worksheets/sheet2.xml"/><Relationship Id="a" Type="` + relNS + `/worksheet" Target="worksheets/orders.xml"/><Relationship Id="fmt" Type="` + relNS + `/styles" Target="styles.xml"/><Relationship Id="ss" Type="` + relNS + `/sharedStrings" Target="sharedStrings.xml"/></Relationships>`,
		"xl/styles.xml":              `<styleSheet xmlns="` + ns + `"><numFmts count="1"><numFmt numFmtId="164" formatCode="000000"/></numFmts><cellXfs count="4"><xf numFmtId="0"/><xf numFmtId="164"/><xf numFmtId="14"/><xf numFmtId="10"/></cellXfs></styleSheet>`,
		"xl/sharedStrings.xml":       `<sst xmlns="` + ns + `" count="3" uniqueCount="2"><si><t>共享名称</t></si><si><r><rPr><b/></rPr><t>富</t></r><r><t>文本</t></r><rPh sb="0" eb="1"><t>ignored</t></rPh></si></sst>`,
		firstPart: `<worksheet xmlns="` + ns + `"><dimension ref='A1:F10'/><cols><col min="2" max="2" width="26" customWidth="1"/></cols><sheetData>
 <row r="1" ht="30" customHeight="1"><c r="A1" t="s"><v>0</v></c><c r="C1" t="inlineStr"><is><t>未改 &amp; 保留</t></is></c></row>
 <row r="2" spans="1:6"><c r='A2' t='s'><v>0</v></c><c r="B2" s="1"><v>12</v></c><c r="C2" s="2" t="n"><v>45292</v></c><c r="D2" t="b"><v>1</v></c><c r="E2"><f>B2*2</f><v>24</v></c><c r="F2" s="3"><v>0.125</v></c></row>
 <row r="3"><c r="B3"><v>3</v></c><c r="C3" t="s"><v>1</v></c><c r="F3" s="1"/></row>
 <row r="6" customHeight="1" ht="18"/>
 <row r="10"><c r="E10"><f>SUM(B2:B3)</f><v>15</v></c></row>
</sheetData><mergeCells count="1"><mergeCell ref="A1:B1"/></mergeCells><pageMargins left="1" right="1" top="1" bottom="1" header="1" footer="1"/></worksheet>`,
		secondPart:            `<worksheet xmlns="` + ns + `"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>Summary</t></is></c><c r="B1"><f>'订单 &amp; 税'!B2</f><v>12</v></c></row></sheetData></worksheet>`,
		"docProps/custom.xml": `<?xml version="1.0"?><props comment="unchanged"/>`,
	}
}

func makeZip(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var dst bytes.Buffer
	w := zip.NewWriter(&dst)
	if err := w.SetComment("preserve me"); err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range parts {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, name := range names {
		out, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Comment: "part " + name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(out, parts[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return dst.Bytes()
}

func getParts(t *testing.T, data []byte, raw bool) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if z.Comment != "preserve me" {
		t.Fatal("lost archive comment")
	}
	parts := map[string]string{}
	for _, f := range z.File {
		if f.Comment != "part "+f.Name {
			t.Fatalf("lost part metadata %s", f.Name)
		}
		var r io.Reader
		if raw {
			r, err = f.OpenRaw()
		} else {
			var c io.ReadCloser
			c, err = f.Open()
			if err == nil {
				defer c.Close()
				r = c
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		buf, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		parts[f.Name] = string(buf)
	}
	return parts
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

func TestWorkbookSheetIdentityAndRawDisplay(t *testing.T) {
	data := makeZip(t, fixtureParts())
	h := openTestBook(t, data)
	v := h.views["left"]
	tabs := findNode(v.Root, "sheets")
	if tabs == nil || tabs.Type != "tabs" || len(tabs.Props.Items) != 2 || tabs.Props.Items[0].Title != "订单 & 税" || tabs.Props.Items[1].Title != "Summary" {
		t.Fatal("missing sheet tabs")
	}
	p := h.query("left", 0, 0, 4, 6)
	a, b := p.Rows[0].Cells, p.Rows[1].Cells
	if a[0].Value != "共享名称" || a[0].ReadOnly || !a[1].ReadOnly || a[2].Value != "未改 & 保留" {
		t.Fatalf("merged row: %+v", a)
	}
	if b[1].Value != "12" || b[1].Display != "000012" || b[2].Kind != "date" || b[2].Value != "45292" || b[2].Display != "2024-01-01" ||
		b[3].Kind != "boolean" || b[4].Value != "=B2*2" || b[4].Kind != "formula" || b[4].Display != "24" || b[5].Display != "12.50%" {
		t.Fatalf("raw/display: %+v", b)
	}
	if cell := p.Rows[2].Cells[2]; cell.Value != "富文本" || !cell.ReadOnly {
		t.Fatalf("rich text: %+v", cell)
	}
	h.view("right")
	st := h.state
	h.apply("right", "sheets", "select", map[string]string{"id": tabs.Props.Items[1].ID})
	if h.state != st || h.views["right"].ViewVersion != 2 || h.views["left"].ViewVersion != 1 {
		t.Fatal("view leaked across split")
	}
	second := h.query("right", 0, 0, 1, 2)
	if second.Rows[0].Cells[0].Value != "Summary" || second.Rows[0].ID == p.Rows[0].ID || second.Columns[0].ID == p.Columns[0].ID {
		t.Fatal("wrong sheet or ID reuse")
	}
	if err := h.send("right", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(p, 0, 0, "text", "wrong sheet")}}); err == nil {
		t.Fatal("cross-sheet edit accepted")
	}
	if !bytes.Equal(h.save(), data) {
		t.Fatal("navigation changed source bytes")
	}
}

func TestWorkbookPatchAndAtomicHistory(t *testing.T) {
	original := fixtureParts()
	data := makeZip(t, original)
	h := openTestBook(t, data)
	before := h.state
	page := h.query("left", 0, 0, 14, 9)
	first := changeCell(page, 1, 0, "text", " 001 & <茶>\n新 ")
	for _, bad := range []gp.GridEdit{first, changeCell(page, 0, 1, "text", "bad"), changeCell(page, 2, 2, "text", "rich"), changeCell(page, 1, 2, "date", "2025-02-29")} {
		err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{first, bad}})
		if err == nil || before != h.state || !bytes.Equal(h.save(), data) {
			t.Fatalf("not atomic: %+v %v", bad, err)
		}
	}
	h.edit("left", first, changeCell(page, 1, 1, "number", "42"), changeCell(page, 1, 2, "date", "2024-01-02"), changeCell(page, 1, 3, "boolean", "false"), changeCell(page, 1, 4, "formula", "=B2*3"),
		changeCell(page, 2, 5, "number", "4"), changeCell(page, 5, 1, "text", "self closing"), changeCell(page, 3, 2, "text", "=not a formula"), changeCell(page, 13, 8, "text", "尾行"))
	after := h.state
	if after.Revision != 1 || !after.CanUndo {
		t.Fatal("not a single action")
	}
	out := h.save()
	inRaw, outRaw := getParts(t, data, true), getParts(t, out, true)
	for _, part := range []string{secondPart, "xl/styles.xml", "docProps/custom.xml", "_rels/.rels", "xl/_rels/workbook.xml.rels", "[Content_Types].xml"} {
		if inRaw[part] != outRaw[part] {
			t.Errorf("unchanged part was recompressed: %s", part)
		}
	}
	saved := getParts(t, out, false)
	for _, raw := range []string{`<mergeCell ref="A1:B1"/>`, `<f>SUM(B2:B3)</f>`, `<c r="C1" t="inlineStr"><is><t>未改 &amp; 保留</t></is></c>`, `<col min="2" max="2" width="26" customWidth="1"/>`, "A1:I14", "<f>B2*3</f>"} {
		if !strings.Contains(saved[firstPart], raw) {
			t.Errorf("missing %s: %s", raw, saved[firstPart])
		}
	}
	if !strings.Contains(saved["xl/workbook.xml"], `fullCalcOnLoad="1"`) {
		t.Fatal("workbook will not recalculate on open")
	}
	reopened := openTestBook(t, out)
	p := reopened.query("left", 0, 0, 14, 9)
	if p.Rows[0].Cells[0].Value != "共享名称" || p.Rows[1].Cells[0].Value != first.Value || p.Rows[1].Cells[1].Display != "000042" ||
		p.Rows[1].Cells[2].Value != "45293" || p.Rows[1].Cells[4].Value != "=B2*3" || p.Rows[2].Cells[5].Display != "000004" ||
		p.Rows[3].Cells[2].Kind != "text" || p.Rows[5].Cells[1].Value != "self closing" || p.Rows[13].Cells[8].Value != "尾行" {
		t.Fatalf("reopen mismatch: %s", saved[firstPart])
	}
	h.apply("left", "", "undo", nil)
	if h.state.StateID != before.StateID || !bytes.Equal(h.save(), data) {
		t.Fatal("undo did not restore exact original")
	}
	h.apply("left", "", "redo", nil)
	if h.state.StateID != after.StateID || !bytes.Equal(h.save(), out) {
		t.Fatal("redo did not restore saved state")
	}
}

func TestWorkbookProtectedAndInvalidInput(t *testing.T) {
	parts := fixtureParts()
	parts[secondPart] = strings.Replace(parts[secondPart], "</worksheet>", `<sheetProtection sheet="1"/></worksheet>`, 1)
	h := openTestBook(t, makeZip(t, parts))
	p := h.query("left", 0, 0, 2, 2)
	if !p.Rows[1].Cells[1].ReadOnly || findNode(h.views["left"].Root, "cells").Props.Editable {
		t.Fatal("protected workbook exposed edits")
	}
	if err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(p, 1, 1, "number", "99")}}); err == nil {
		t.Fatal("protected edit")
	}
	if err := h.session.(gp.FileWriter).Serialize(t.Context(), 0, io.Discard); err == nil {
		t.Fatal("protected serialization")
	}
	for _, src := range [][]byte{[]byte("invalid"), makeZip(t, map[string]string{"../escape.xml": "bad"})} {
		s, _, err := openBytes(t, src, "edit")
		var rpc *gp.RPCError
		if s != nil || !errors.As(err, &rpc) {
			t.Fatalf("invalid file %v", err)
		}
	}
}

func TestWorkbookProtectionFlags(t *testing.T) {
	for _, tc := range []struct {
		markup string
		locked bool
	}{
		{`<workbookProtection/>`, false},
		{`<workbookProtection lockWindows="0" lockStructure="false"/>`, false},
		{`<workbookProtection lockWindows="true"/>`, true},
		{`<workbookProtection lockStructure="1"/>`, true},
		{`<workbookProtection workbookPassword="B411"/>`, true},
		{`<workbookProtection revisionsHashValue="protected"/>`, true},
	} {
		parts := fixtureParts()
		parts["xl/workbook.xml"] = strings.Replace(parts["xl/workbook.xml"], "<bookViews>", tc.markup+"<bookViews>", 1)
		h := openTestBook(t, makeZip(t, parts))
		if findNode(h.views["left"].Root, "cells").Props.Editable == tc.locked {
			t.Errorf("wrong protection check for %s", tc.markup)
		}
	}
}
