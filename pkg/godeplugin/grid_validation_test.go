package godeplugin

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func gridRequest() RangeRequest {
	return RangeRequest{SessionID: "s", ViewID: "left", NodeID: "sheet", ViewVersion: 1, Rows: 50, Cols: 12}
}

func gridPage(req RangeRequest) RangeResult {
	return RangeResult{
		SessionID: req.SessionID, ViewID: req.ViewID, NodeID: req.NodeID,
		Revision: req.Revision, ViewVersion: req.ViewVersion,
		TotalRows: 1, TotalCols: 2,
		Columns: []GridColumn{{ID: "c1", Title: ""}, {ID: "c2", Title: "Qty"}},
		Rows: []GridRow{{ID: "r1", Cells: []GridCell{
			{ColumnID: "c1", Kind: "text", Value: "0007"},
			{ColumnID: "c2", Kind: "formula", Value: "=1+1", Display: "2", Tone: "accent", Tip: "Sum", ReadOnly: true},
		}}},
	}
}

func gridControl() *Node {
	return &Node{ID: "sheet", Type: "grid", Props: NodeProps{Editable: true},
		Events: []string{"grid.edit", "grid.sort", "grid.filter", "grid.insertRow", "grid.deleteRow", "grid.insertColumn", "grid.deleteColumn", "grid.renameColumn"}}
}

func assertGridError(t *testing.T, err error, code int) {
	t.Helper()
	var rpc *RPCError
	if code == 0 && err != nil || code != 0 && (!errors.As(err, &rpc) || rpc.Code != code) {
		t.Fatalf("want %d, got %v", code, err)
	}
}

func TestGridRange(t *testing.T) {
	root := sampleControls()
	if HasGrid(nil) || HasGrid(root) {
		t.Fatal("ordinary form recognized as grid")
	}
	root.Children = append(root.Children, *gridControl())
	if !HasGrid(root) {
		t.Fatal("nested grid not found")
	}
	assertGridError(t, ValidateGridQuery(root, gridRequest()), 0)
	for _, tc := range []struct {
		name   string
		change func(*RangeRequest)
		code   int
	}{
		{"missing session", func(q *RangeRequest) { q.SessionID = "" }, CodeValidation},
		{"invalid view", func(q *RangeRequest) { q.ViewID = " x" }, CodeValidation},
		{"missing node", func(q *RangeRequest) { q.NodeID = "" }, CodeValidation},
		{"missing version", func(q *RangeRequest) { q.ViewVersion = 0 }, CodeValidation},
		{"large version", func(q *RangeRequest) { q.ViewVersion = 1 << 53 }, CodeValidation},
		{"large revision", func(q *RangeRequest) { q.Revision = 1 << 53 }, CodeValidation},
		{"negative row", func(q *RangeRequest) { q.Row = -1 }, CodeValidation},
		{"negative column", func(q *RangeRequest) { q.Col = -1 }, CodeValidation},
		{"no rows", func(q *RangeRequest) { q.Rows = 0 }, CodeValidation},
		{"no columns", func(q *RangeRequest) { q.Cols = 0 }, CodeValidation},
		{"overflow", func(q *RangeRequest) { q.Row = int(^uint(0) >> 1) }, CodeLimit},
		{"too high", func(q *RangeRequest) { q.Rows = MaxGridRows + 1 }, CodeLimit},
		{"too wide", func(q *RangeRequest) { q.Cols = MaxGridCols + 1 }, CodeLimit},
		{"not a grid", func(q *RangeRequest) { q.NodeID = "value" }, CodeForbidden},
		{"unknown node", func(q *RangeRequest) { q.NodeID = "missing" }, CodeForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := gridRequest()
			tc.change(&req)
			assertGridError(t, ValidateGridQuery(root, req), tc.code)
		})
	}
}

func TestGridPage(t *testing.T) {
	q := gridRequest()
	for _, tc := range []struct {
		name   string
		change func(*RangeResult)
		code   int
	}{
		{"valid", func(*RangeResult) {}, 0},
		{"wrong session", func(r *RangeResult) { r.SessionID = "s2" }, CodeStale},
		{"wrong view", func(r *RangeResult) { r.ViewID = "other" }, CodeStale},
		{"wrong node", func(r *RangeResult) { r.NodeID = "other" }, CodeStale},
		{"wrong revision", func(r *RangeResult) { r.Revision++ }, CodeStale},
		{"wrong version", func(r *RangeResult) { r.ViewVersion++ }, CodeStale},
		{"negative total", func(r *RangeResult) { r.TotalCols = -1 }, CodeValidation},
		{"too many rows", func(r *RangeResult) { r.Rows = make([]GridRow, MaxGridRows+1) }, CodeLimit},
		{"too many columns", func(r *RangeResult) { r.Columns = make([]GridColumn, MaxGridCols+1) }, CodeLimit},
		{"too many cells", func(r *RangeResult) { r.Rows[0].Cells = make([]GridCell, MaxGridCols+1) }, CodeLimit},
		{"partial rows", func(r *RangeResult) { r.TotalRows++ }, CodeValidation},
		{"partial columns", func(r *RangeResult) { r.TotalCols++ }, CodeValidation},
		{"duplicate row", func(r *RangeResult) { r.TotalRows++; r.Rows = append(r.Rows, r.Rows[0]) }, CodeValidation},
		{"duplicate column", func(r *RangeResult) { r.Columns[1].ID = "c1" }, CodeValidation},
		{"bad row", func(r *RangeResult) { r.Rows[0].ID = "" }, CodeValidation},
		{"bad column", func(r *RangeResult) { r.Columns[0].ID = "x\n" }, CodeValidation},
		{"missing cell", func(r *RangeResult) { r.Rows[0].Cells = r.Rows[0].Cells[:1] }, CodeValidation},
		{"wrong cell", func(r *RangeResult) { r.Rows[0].Cells[0].ColumnID = "c2" }, CodeValidation},
		{"unexpected kind", func(r *RangeResult) { r.Rows[0].Cells[0].Kind = "html" }, CodeValidation},
		{"unexpected tone", func(r *RangeResult) { r.Rows[0].Cells[0].Tone = "pink" }, CodeValidation},
		{"invalid UTF8", func(r *RangeResult) { r.Rows[0].Cells[0].Value = "\xff" }, CodeValidation},
		{"encoded limit", func(r *RangeResult) { r.Rows[0].Cells[0].Value = strings.Repeat("<", MaxGridPageBytes/4) }, CodeLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := gridPage(q)
			tc.change(&page)
			assertGridError(t, ValidateRangeResult(q, page), tc.code)
		})
	}
	page := gridPage(q)
	q.Row = 1
	page.Rows = []GridRow{}
	assertGridError(t, ValidateRangeResult(q, page), 0)
	q.Col = 10
	page.Columns = []GridColumn{}
	assertGridError(t, ValidateRangeResult(q, page), 0)
	q.Row = 0
	page.Rows = []GridRow{{ID: "r1", Cells: []GridCell{}}}
	assertGridError(t, ValidateRangeResult(q, page), 0)
}

func TestGridPageWireRejectsMissingData(t *testing.T) {
	raw, _ := json.Marshal(gridPage(gridRequest()))
	for _, bad := range []string{
		strings.Replace(string(raw), `"revision":0,`, "", 1),
		strings.Replace(string(raw), `"revision":0,`, `"revision":1,"revision":0,`, 1),
		strings.Replace(string(raw), `"totalCols":2,`, `"totalCols":null,`, 1),
		strings.Replace(string(raw), `"value":"0007"`, `"value":"other","value":"0007"`, 1),
		strings.Replace(string(raw), `"value":"0007"`, `"Value":"0007"`, 1),
		strings.Replace(string(raw), `"value":"0007"`, `"value":null`, 1),
		strings.Replace(string(raw), `"value":"0007"`, `"extra":true`, 1),
		strings.Replace(string(raw), `"title":""`, `"title":null`, 1),
		strings.Replace(string(raw), `"totalRows":1`, `"totalRows":1`+strings.Repeat(" ", MaxGridPageBytes), 1),
	} {
		var res RangeResult
		if err := json.Unmarshal([]byte(bad), &res); err == nil {
			t.Fatal("decoded incomplete or oversized grid page")
		}
	}
}

func TestDecodeGridPageContract(t *testing.T) {
	q := gridRequest()
	p := gridPage(q)
	raw, _ := json.Marshal(p)
	page, err := DecodeRangeResult(q, raw)
	if err != nil || !reflect.DeepEqual(page, p) {
		t.Fatalf("round trip: %+v, %v", page, err)
	}
	_, err = DecodeRangeResult(q, append(raw, '0'))
	assertGridError(t, err, CodeValidation)
	_, err = DecodeRangeResult(q, append(raw, make([]byte, MaxGridPageBytes)...))
	assertGridError(t, err, CodeLimit)
	for axis, elem := range map[string]string{
		"columns": `{"id":"c","title":""},`,
		"rows":    `{"id":"r","cells":[]},`,
		"cells":   `{"columnId":"c1","kind":"text","value":""},`,
	} {
		t.Run(axis, func(t *testing.T) {
			data := strings.Replace(string(raw), `"`+axis+`":[`, `"`+axis+`":[`+strings.Repeat(elem, MaxGridRows+1), 1)
			_, err := DecodeRangeResult(q, []byte(data))
			assertGridError(t, err, CodeLimit)
		})
	}
}

func TestGridControl(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Node)
		code   int
	}{
		{"all events", func(*Node) {}, 0},
		{"readonly", func(n *Node) {
			n.Props = NodeProps{SortColumn: "c1", SortDirection: "asc", Filter: "abc"}
			n.Events = []string{"grid.sort", "grid.filter"}
		}, 0},
		{"unknown event", func(n *Node) { n.Events = []string{"grid.deleteAll"} }, CodeValidation},
		{"duplicate", func(n *Node) { n.Events = append(n.Events, "grid.sort") }, CodeValidation},
		{"non grid event", func(n *Node) { n.Events = []string{"change"} }, CodeValidation},
		{"bad sort", func(n *Node) { n.Props.SortDirection = "ascending" }, CodeValidation},
		{"no sort column", func(n *Node) { n.Props.SortDirection = "asc" }, CodeValidation},
		{"bad column", func(n *Node) { n.Props.SortDirection = "desc"; n.Props.SortColumn = " x" }, CodeValidation},
		{"unexpected props", func(n *Node) { n.Type = "text"; n.Events = nil }, CodeValidation},
		{"nested", func(n *Node) { n.Children = []Node{{ID: "x", Type: "column"}} }, CodeValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := gridControl()
			tc.change(n)
			assertGridError(t, ValidateView(ViewResult{ViewVersion: 1, Root: n}), tc.code)
		})
	}
}

func TestGridEvents(t *testing.T) {
	const edit = `{"rowId":"r","columnId":"c","kind":"text","value":"=001"}`
	const batch = `{"edits":[` + edit + `]}`
	for _, tc := range []struct {
		name, typ, data string
		readOnly        bool
		code            int
	}{
		{"edit", "grid.edit", batch, false, 0},
		{"edit denied", "grid.edit", batch, true, CodeForbidden},
		{"sort", "grid.sort", `{"columnId":"c","direction":"asc"}`, true, 0},
		{"reset sort", "grid.sort", `{"columnId":"c","direction":"none"}`, true, 0},
		{"unknown sort", "grid.sort", `{"columnId":"c","direction":"move"}`, false, CodeValidation},
		{"filter", "grid.filter", `{"query":""}`, true, 0},
		{"empty filter", "grid.filter", `{}`, false, CodeValidation},
		{"duplicate", "grid.filter", `{"query":"","query":"other"}`, false, CodeValidation},
		{"not a string", "grid.filter", `{"query":null}`, false, CodeValidation},
		{"add row", "grid.insertRow", `{"position":"before","rowId":"r"}`, false, 0},
		{"add first row", "grid.insertRow", `{"position":"after"}`, false, 0},
		{"bad position", "grid.insertRow", `{"position":"top"}`, false, CodeValidation},
		{"mixed id", "grid.insertRow", `{"position":"after","columnId":"c"}`, false, CodeValidation},
		{"remove row", "grid.deleteRow", `{"rowId":"r"}`, false, 0},
		{"remove missing row", "grid.deleteRow", `{}`, false, CodeValidation},
		{"add col", "grid.insertColumn", `{"position":"after","columnId":"c","title":"id"}`, false, 0},
		{"remove col", "grid.deleteColumn", `{"columnId":"c"}`, false, 0},
		{"remove denied", "grid.deleteColumn", `{"columnId":"c"}`, true, CodeForbidden},
		{"rename", "grid.renameColumn", `{"columnId":"c","title":"new"}`, false, 0},
		{"rename blank", "grid.renameColumn", `{"columnId":"c"}`, false, 0},
		{"unknown fields", "grid.renameColumn", `{"columnId":"c","position":"before"}`, false, CodeValidation},
		{"unknown event", "grid.script", `{}`, false, CodeForbidden},
		{"missing edits", "grid.edit", `{}`, false, CodeValidation},
		{"empty edits", "grid.edit", `{"edits":[]}`, false, CodeValidation},
		{"repeated cell", "grid.edit", `{"edits":[` + edit + "," + edit + `]}`, false, CodeValidation},
		{"wrong kind", "grid.edit", strings.Replace(batch, "text", "image", 1), false, CodeValidation},
		{"missing value", "grid.edit", strings.Replace(batch, `,"value":"=001"`, "", 1), false, CodeValidation},
		{"numeric value", "grid.edit", strings.Replace(batch, `"=001"`, "3", 1), false, CodeValidation},
		{"duplicate key", "grid.edit", strings.Replace(batch, `"=001"`, `"","value":"x"`, 1), false, CodeValidation},
		{"extra member", "grid.edit", strings.Replace(batch, `"=001"`, `"","path":"/"`, 1), false, CodeValidation},
		{"trailing", "grid.edit", batch + "{}", false, CodeValidation},
		{"large cell", "grid.edit", strings.Replace(batch, "=001", strings.Repeat("a", MaxViewBytes+1), 1), false, 0},
		{"over budget", "grid.edit", strings.Replace(batch, "=001", strings.Repeat("a", MaxGridPageBytes), 1), false, CodeLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertGridError(t, ValidateEvent(gridControl(), EventRequest{NodeID: "sheet", Type: tc.typ, Payload: json.RawMessage(tc.data)}, tc.readOnly), tc.code)
		})
	}
	n := gridControl()
	n.Props.Editable = false
	assertGridError(t, ValidateEvent(n, EventRequest{NodeID: "sheet", Type: "grid.edit", Payload: json.RawMessage(batch)}, false), CodeForbidden)
	n.Props.Disabled = true
	assertGridError(t, ValidateGridQuery(n, gridRequest()), CodeForbidden)
}

func TestGridEditCountLimit(t *testing.T) {
	edits := make([]GridEdit, MaxGridEdits+1)
	for i := range edits {
		edits[i] = GridEdit{RowID: strconv.Itoa(i), ColumnID: "c", Kind: "text"}
	}
	for n := MaxGridEdits; n <= MaxGridEdits+1; n++ {
		body, err := json.Marshal(GridEditPayload{Edits: edits[:n]})
		if err != nil {
			t.Fatal(err)
		}
		code := 0
		if n > MaxGridEdits {
			code = CodeLimit
		}
		assertGridError(t, ValidateEvent(gridControl(), EventRequest{NodeID: "sheet", Type: "grid.edit", Payload: body}, false), code)
	}
}

func BenchmarkDecodeGridPage(b *testing.B) {
	req := gridRequest()
	req.Cols, req.Rows = MaxGridCols, MaxGridRows
	p := gridPage(req)
	p.TotalCols, p.TotalRows = req.Cols, req.Rows
	p.Columns = make([]GridColumn, p.TotalCols)
	p.Rows = make([]GridRow, p.TotalRows)
	for i := range p.Columns {
		p.Columns[i] = GridColumn{ID: "c" + strconv.Itoa(i), Title: "Title"}
	}
	for i := range p.Rows {
		p.Rows[i] = GridRow{ID: "r" + strconv.Itoa(i), Cells: make([]GridCell, p.TotalCols)}
		for j, c := range p.Columns {
			p.Rows[i].Cells[j] = GridCell{ColumnID: c.ID, Kind: "text", Value: "00001"}
		}
	}
	data, err := json.Marshal(p)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := DecodeRangeResult(req, data); err != nil {
			b.Fatal(err)
		}
	}
}
