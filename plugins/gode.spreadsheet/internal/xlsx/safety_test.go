package xlsx

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestSaveMustNotOutgrowReopenLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cells, rows int
	}{
		{"cell", maxCells - 1, 10}, {"row", 20, maxRowsIndexed - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := openTestBook(t, makeZip(t, fixtureParts()))
			// Exercise the boundary without allocating a million cells for every test.
			b := h.session.(*book)
			b.cellCount, b.rowCount = tc.cells, tc.rows
			p := h.query("left", 0, 0, 9, 4)
			h.edit("left", changeCell(p, 3, 0, "text", "last free slot"))
			before := h.save()
			state := h.state
			var rpc *gp.RPCError
			err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{
				changeCell(p, 1, 1, "number", "555"),
				changeCell(p, 4, 0, "text", "over limit"),
			}})
			if !errors.As(err, &rpc) || rpc.Code != gp.CodeLimit || h.state != state || !bytes.Equal(h.save(), before) {
				t.Fatalf("expected rejection and byte-for-byte rollback, got %v", err)
			}
			h.apply("left", "", "undo", nil)
			h.edit("left", changeCell(p, 4, 0, "text", "slot available after undo"))
			openTestBook(t, h.save())
		})
	}
}
func TestFormulaOnlyRefersToThisWorkbook(t *testing.T) {
	parts := fixtureParts()
	parts["xl/workbook.xml"] = strings.Replace(parts["xl/workbook.xml"], `name="Summary"`, `name="O'Brien" state="hidden"`, 1)
	h := openTestBook(t, makeZip(t, parts))
	p := h.query("left", 0, 0, 6, 6)
	for _, formula := range []string{"='Other.xlsx'!A1", "=Missing!A1+5", "='A sheet'!C1"} {
		if err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(p, 1, 4, "formula", formula)}}); err == nil || h.state.Revision != 0 {
			t.Errorf("accepted a new reference to an unknown sheet %q", formula)
		}
	}
	h.edit("left", changeCell(p, 1, 4, "formula", "='O''BRIEN'!A1+'订单 & 税'!$C$1"))
}
func TestOnlySupportedValidationRangesAreEditable(t *testing.T) {
	for _, fragment := range []string{
		`<dataValidations><dataValidation type="list"/></dataValidations>`,
		`<extLst><ext uri="validation"><x14:dataValidations xmlns:x14="http://schemas.microsoft.com/office/spreadsheetml/2009/9/main"><x14:dataValidation type="list"><xm:sqref xmlns:xm="http://schemas.microsoft.com/office/excel/2006/main">A4</xm:sqref></x14:dataValidation></x14:dataValidations></ext></extLst>`,
		`<mc:AlternateContent xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006"><mc:Fallback><sheetProtection sheet="1"/></mc:Fallback></mc:AlternateContent>`,
	} {
		parts := fixtureParts()
		parts[firstPart] = strings.Replace(parts[firstPart], "</worksheet>", fragment+"</worksheet>", 1)
		h := openTestBook(t, makeZip(t, parts))
		if !h.query("left", 3, 0, 1, 1).Rows[0].Cells[0].ReadOnly {
			t.Errorf("unhandled rule did not prevent editing: %.40s", fragment)
		}
	}
}
func TestUnsupportedDurationIsNotTimeOfDay(t *testing.T) {
	// A clock formatter discards days. Leave unsupported duration formats raw.
	for _, format := range []string{"[h]:mm:ss", "[hh]:mm", "[m]:ss", "[ss].00"} {
		if got := classifyDate(format); got != notDate {
			t.Errorf("elapsed time %q treated as date type %d", format, got)
		}
	}
}

func TestStructuredTablesKeepDefinitionsInSync(t *testing.T) {
	p := fixtureParts()
	const table = "xl/tables/table1.xml"
	// A structured table keeps its headers and formulas outside the cells.
	p[firstPart] = strings.Replace(p[firstPart], "</worksheet>", `<tableParts count="1" xmlns:r="`+relNS+`"><tablePart r:id="table1"/></tableParts></worksheet>`, 1)
	p["xl/worksheets/_rels/orders.xml.rels"] = `<Relationships xmlns="` + packageNS + `"><Relationship Id="table1" Type="` + relNS + `/table" Target="../tables/table1.xml"/></Relationships>`
	p["[Content_Types].xml"] = strings.Replace(p["[Content_Types].xml"], "</Types>", `<Override PartName="/xl/tables/table1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.table+xml"/></Types>`, 1)
	p[table] = `<table xmlns="` + ns + `" id="1" name="Items" displayName="Items" ref="A5:C9" totalsRowCount="1"><tableColumns count="3"><tableColumn id="1" name="Item"/><tableColumn id="2" name="Qty"/><tableColumn id="3" name="Total"><calculatedColumnFormula>Items[[#This Row],[Qty]]*10</calculatedColumnFormula></tableColumn></tableColumns></table>`
	original := makeZip(t, p)
	h := openTestBook(t, original)
	q := h.query("left", 4, 0, 5, 4)
	for i, row := range q.Rows {
		for j, cell := range row.Cells {
			locked := j < 3 && (i == 0 || i == 4 || j == 2)
			if cell.ReadOnly != locked {
				t.Errorf("wrong protection at %d,%d: %+v", i, j, cell)
			}
		}
	}
	if err := h.send("left", "cells", "grid.edit", gp.GridEditPayload{Edits: []gp.GridEdit{changeCell(q, 1, 1, "number", "40"), changeCell(q, 0, 0, "text", "rename")}}); err == nil || !bytes.Equal(original, h.save()) {
		t.Fatal("a mixed paste broke table metadata")
	}
	h.edit("left", changeCell(q, 1, 1, "number", "45"))
	out := h.save()
	if getParts(t, out, true)[table] != getParts(t, original, true)[table] || openTestBook(t, out).query("left", 5, 1, 1, 1).Rows[0].Cells[0].Value != "45" {
		t.Fatal("expected to preserve table definitions while updating a body cell")
	}
	delete(p, table)
	if s, _, err := openBytes(t, makeZip(t, p), "edit"); err == nil && s.(*book).reason == "" {
		t.Fatal("unresolved table allowed edits")
	}
}

func TestFullBlockSaveAndUndo(t *testing.T) {
	parts := fixtureParts()
	parts[firstPart] = `<worksheet xmlns="` + ns + `"><dimension ref="A1:CV100"/><sheetData/></worksheet>`
	original := makeZip(t, parts)
	h := openTestBook(t, original)
	var edits []gp.GridEdit
	for left := 0; left < 100; left += gp.MaxGridCols {
		p := h.query("left", 0, left, 100, min(100-left, gp.MaxGridCols))
		for i, row := range p.Rows {
			for j := range row.Cells {
				edits = append(edits, changeCell(p, i, j, "text", fmt.Sprintf("ID%05d", i*100+j+left)))
			}
		}
	}
	if len(edits) != gp.MaxGridEdits {
		t.Fatal("fixture missed the paste boundary")
	}
	h.edit("left", edits...)
	if h.state.Revision != 1 || !h.state.CanUndo {
		t.Fatal("paste was not atomic")
	}
	saved := h.save()
	reopened := openTestBook(t, saved)
	if g := reopened.query("left", 99, 97, 1, 3); g.Rows[0].Cells[2].Value != "ID09999" || g.TotalRows != 120 || g.TotalCols != 104 {
		t.Fatalf("missing last cell or wrong extents: %+v", g)
	}
	h.apply("left", "", "undo", nil)
	if h.state.CanUndo || !bytes.Equal(original, h.save()) {
		t.Fatal("single undo did not restore original bytes")
	}
	h.apply("left", "", "redo", nil)
	if !bytes.Equal(saved, h.save()) {
		t.Fatal("redo did not reproduce saved image")
	}
}

func TestDateInputRetainsFractionalSeconds(t *testing.T) {
	for _, tc := range []struct {
		input string
		typ   dateFormat
		want  float64
	}{
		{"2024-01-01 12:00:00.500", dateTime, 45292.5 + 0.5/86400},
		{"12:00:00.500", timeOnly, 0.5 + 0.5/86400},
	} {
		raw, err := parseDate(tc.input, tc.typ, false)
		n, parseErr := strconv.ParseFloat(raw, 64)
		if err != nil || parseErr != nil || math.Abs(n-tc.want) > 1e-10 {
			t.Errorf("lost fractional seconds %s: %s, %v", tc.input, raw, err)
		}
	}
	if got := dateLabel("45292.9999999", dateOnly, false); got != "2024-01-01" {
		t.Errorf("date rounded to following day: %s", got)
	}
	if _, err := parseDate("2957004", dateOnly, true); err == nil {
		t.Fatal("1904 date outside year 9999")
	}
}
