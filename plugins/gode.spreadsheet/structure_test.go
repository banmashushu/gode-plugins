package main

import (
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func TestStructuralIDsHistoryAndHeaderRename(t *testing.T) {
	const source = "\ufeffk,\"value\",tail\r\nB,\"1\",\nA,2"
	h := openSheet(t, "data.csv", source)
	v := h.view(t, "a")
	if err := gp.ValidateView(v); err != nil {
		t.Fatal(err)
	}
	h.apply(t, "b", "grid.sort", gp.GridSort{ColumnID: "c1", Direction: "asc"})
	h.order(t, "b", "r2", "r1")
	r := h.apply(t, "b", "grid.insertRow", gp.GridStructure{RowID: "r2", Position: "before"})
	if r.Refresh != "view" || r.ViewVersion != 3 || r.Revision != 1 || h.view(t, "a").ViewVersion != 2 {
		t.Fatalf("insert row %+v", r)
	}
	h.order(t, "a", "r1", "r3", "r2")
	h.order(t, "b", "r3", "r2", "r1")
	h.assertSaved(t, "\ufeffk,\"value\",tail\r\nB,\"1\",\n,,\r\nA,2")
	h.apply(t, "a", "grid.insertColumn", gp.GridStructure{ColumnID: "c1", Position: "after", Title: "new,field"})
	h.apply(t, "a", "grid.renameColumn", gp.GridStructure{ColumnID: "c2", Title: "title"})
	h.apply(t, "b", "grid.edit", batch(edit("r3", "c1", "M"), edit("r3", "c4", "N"), edit("r1", "c2", "3")))
	const changed = "\ufeffk,\"new,field\",\"title\",tail\r\nB,,\"3\",\nM,N,,\r\nA,,2"
	h.assertSaved(t, changed)
	h.order(t, "b", "r2", "r1", "r3")
	p := h.page(t, "a")
	if p.Columns[1].ID != "c4" || p.Columns[2].ID != "c2" || p.Columns[2].Title != "title" {
		t.Fatalf("columns %+v", p.Columns)
	}
	h.apply(t, "a", "grid.deleteRow", gp.GridStructure{RowID: "r3"})
	h.apply(t, "a", "grid.deleteColumn", gp.GridStructure{ColumnID: "c1"})
	h.assertSaved(t, "\ufeff\"new,field\",\"title\",tail\r\n,\"3\",\n,2")
	if h.view(t, "b").Root.Props.SortColumn != "" {
		t.Fatal("sort on removed column")
	}
	for _, e := range []gp.GridEdit{edit("r3", "c2", "wrong"), edit("r1", "c1", "wrong")} {
		_, err := h.send(t, "a", "grid.edit", batch(e))
		checkCode(t, err, gp.CodeValidation)
	}
	h.apply(t, "a", "undo", nil)
	h.apply(t, "a", "undo", nil)
	h.assertSaved(t, changed)
	h.apply(t, "a", "redo", nil)
	h.apply(t, "a", "redo", nil)
	h.assertSaved(t, "\ufeff\"new,field\",\"title\",tail\r\n,\"3\",\n,2")
	for h.state.CanUndo {
		h.apply(t, "a", "undo", nil)
	}
	h.assertSaved(t, source)
	h.apply(t, "a", "grid.insertRow", gp.GridStructure{RowID: "r2", Position: "after"})
	h.order(t, "a", "r1", "r2", "r4")
}

func TestEmptySheetCanStartWithEitherAxis(t *testing.T) {
	for _, first := range []string{"grid.insertRow", "grid.insertColumn"} {
		h := openSheet(t, "a.tsv", "\ufeff")
		p := gp.GridStructure{Position: "after"}
		h.apply(t, "v", first, p)
		if first == "grid.insertColumn" {
			h.assertSaved(t, "\ufeffColumn 1")
			h.apply(t, "v", "grid.insertRow", p)
		}
		h.assertSaved(t, "\ufeffColumn 1\n\"\"")
		h.apply(t, "v", "grid.renameColumn", gp.GridStructure{ColumnID: "c1", Title: "x\ty"})
		h.apply(t, "v", "grid.edit", batch(edit("r1", "c1", "A")))
		h.assertSaved(t, "\ufeff\"x\ty\"\nA")
		_, err := h.send(t, "v", "grid.deleteColumn", gp.GridStructure{ColumnID: "c1"})
		checkCode(t, err, gp.CodeValidation)
		h.apply(t, "v", "grid.deleteRow", gp.GridStructure{RowID: "r1"})
		h.apply(t, "v", "grid.deleteColumn", gp.GridStructure{ColumnID: "c1"})
		h.assertSaved(t, "\ufeff")
		if p := h.page(t, "v"); p.TotalCols != 0 || p.TotalRows != 0 {
			t.Fatalf("not empty %+v", p)
		}
		for h.state.CanUndo {
			h.apply(t, "v", "undo", nil)
		}
		h.assertSaved(t, "\ufeff")
	}
}

func TestStructuralAnchorsAndRaggedHeaders(t *testing.T) {
	h := openSheet(t, "a.csv", "x\r\na,b,c\r\nd\r\n")
	h.apply(t, "v", "grid.filter", gp.GridFilter{Query: "d"})
	for _, p := range []gp.GridStructure{{Position: "before"}, {RowID: "r1", Position: "after"}, {RowID: "r2", Position: "incorrect"}} {
		_, err := h.send(t, "v", "grid.insertRow", p)
		checkCode(t, err, gp.CodeValidation)
	}
	_, err := h.send(t, "v", "grid.deleteRow", gp.GridStructure{RowID: "r1"})
	checkCode(t, err, gp.CodeValidation)
	h.apply(t, "v", "grid.filter", gp.GridFilter{})
	h.apply(t, "v", "grid.deleteRow", gp.GridStructure{RowID: "r1"})
	// Retain the two still addressable columns after deleting the only wide record.
	h.assertSaved(t, "x,,\r\nd\r\n")
	h.apply(t, "v", "grid.insertRow", gp.GridStructure{RowID: "r2", Position: "after"})
	h.assertSaved(t, "x\r\nd\r\n,,\r\n")
}

func TestStructuralChangesDoNotMergeLineBreaksOrConsumeLiteralBOM(t *testing.T) {
	h := openSheet(t, "mixed.csv", "header\rfirst\nlast")
	h.apply(t, "v", "grid.edit", batch(edit("r1", "c1", "")))
	h.assertSaved(t, "header\r\"\"\nlast")

	h = openSheet(t, "mixed.csv", "header\rremove\n\nlast")
	h.apply(t, "v", "grid.deleteRow", gp.GridStructure{RowID: "r1"})
	h.assertSaved(t, "header\r\"\"\nlast")

	h = openSheet(t, "bom.csv", "first,\ufeffliteral\nx,y")
	h.apply(t, "v", "grid.deleteColumn", gp.GridStructure{ColumnID: "c1"})
	h.assertSaved(t, "\"\ufeffliteral\"\ny")
}

func TestDeleteLastRowPreservesEndOfFileConvention(t *testing.T) {
	for _, tc := range []struct {
		name, original, last, want string
	}{
		{"only data row", "key\r\nvalue", "r1", "key"},
		{"mixed without terminator", "k\r\nfirst\nlast", "r2", "k\r\nfirst"},
		{"empty survivor", "k\n\nlast", "r2", "k\n\"\""},
		{"empty header", "\nlast", "r1", "\"\""},
		{"with terminator", "k\r\nfirst\r\nlast\r\n", "r2", "k\r\nfirst\r\n"},
		{"mixed with terminator", "k\nfirst\r\nlast\n", "r2", "k\nfirst\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := openSheet(t, "data.csv", tc.original)
			h.apply(t, "v", "grid.deleteRow", gp.GridStructure{RowID: tc.last})
			h.assertSaved(t, tc.want)
			h.apply(t, "v", "undo", nil)
			h.assertSaved(t, tc.original)
			h.apply(t, "v", "redo", nil)
			h.assertSaved(t, tc.want)
		})
	}
}
