package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type snapshot struct{ *strings.Reader }

func (s snapshot) SHA256() string {
	buf := make([]byte, s.Size())
	_, _ = s.ReadAt(buf, 0)
	return fmt.Sprintf("%x", sha256.Sum256(buf))
}

type harness struct {
	gp.Session
	state gp.State
}

func load(ctx context.Context, name, content, mode string) (*harness, error) {
	src := snapshot{strings.NewReader(content)}
	req := gp.OpenRequest{
		SessionID: "s", ProviderID: "delimited", Mode: mode, Renderer: "native",
		Source: &gp.Source{Name: name, Kind: "text", Size: src.Size(), DocumentID: "doc"},
	}
	d, state, err := (provider{}).Open(ctx, req, src)
	return &harness{d, state}, err
}

func openSheet(t testing.TB, name, content string) *harness {
	t.Helper()
	h, err := load(t.Context(), name, content, "edit")
	if err != nil {
		t.Fatal(err)
	}
	if h.state.Revision != 0 || h.state.StateID == "" || h.state.CanUndo || h.state.CanRedo {
		t.Fatalf("initial state %+v", h.state)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	return h
}

func (h *harness) view(t testing.TB, id string) gp.ViewResult {
	t.Helper()
	v, err := h.View(t.Context(), gp.ViewRequest{SessionID: "s", ViewID: id, Revision: h.state.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if v.Root == nil || v.Root.Type != "grid" || v.Root.ID != "sheet" || v.Revision != h.state.Revision {
		t.Fatalf("view %+v", v)
	}
	return v
}

func (h *harness) request(t testing.TB, id string) gp.RangeRequest {
	t.Helper()
	v := h.view(t, id)
	return gp.RangeRequest{SessionID: "s", ViewID: id, NodeID: "sheet", Revision: v.Revision, ViewVersion: v.ViewVersion, Rows: 50, Cols: 12}
}

func (h *harness) query(t testing.TB, q gp.RangeRequest) gp.RangeResult {
	t.Helper()
	r, err := h.Session.(gp.DataProvider).Query(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if r.SessionID != q.SessionID || r.ViewID != q.ViewID || r.NodeID != q.NodeID || r.Revision != q.Revision || r.ViewVersion != q.ViewVersion || r.Rows == nil || r.Columns == nil {
		t.Fatalf("incorrect page envelope %+v", r)
	}
	return r
}

func (h *harness) page(t testing.TB, id string) gp.RangeResult {
	t.Helper()
	return h.query(t, h.request(t, id))
}

func (h *harness) assertSaved(t testing.TB, want string) {
	t.Helper()
	var out strings.Builder
	if err := h.Session.(gp.FileWriter).Serialize(t.Context(), h.state.Revision, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != want {
		t.Fatalf("saved %q, want %q", out.String(), want)
	}
}

func checkCode(t testing.TB, err error, code int) {
	t.Helper()
	var rpc *gp.RPCError
	if !errors.As(err, &rpc) || rpc.Code != code {
		t.Fatalf("expected error %d, got %v", code, err)
	}
}

func TestPageKeepsQuotedFieldsMixedEndingsAndRaggedRows(t *testing.T) {
	const text = "\ufeffname,\"a,b\",qty\r\n\"Café \"\"A\"\"\",\"x\r\ny\nz\",00012345678901234567890,\n\r\nonly"
	h := openSheet(t, "stock.CSV", text)
	p := h.page(t, "v")
	want := []gp.GridColumn{{ID: "c1", Title: "name"}, {ID: "c2", Title: "a,b"}, {ID: "c3", Title: "qty"}, {ID: "c4", Title: ""}}
	if p.ViewVersion != 1 || p.TotalRows != 3 || p.TotalCols != 4 || !slices.Equal(p.Columns, want) || len(p.Rows) != 3 {
		t.Fatalf("page %+v", p)
	}
	for i, vals := range [][]string{{"Café \"A\"", "x\r\ny\nz", "00012345678901234567890", ""}, {"", "", "", ""}, {"only", "", "", ""}} {
		if p.Rows[i].ID != fmt.Sprintf("r%d", i+1) || len(p.Rows[i].Cells) != 4 {
			t.Fatalf("row %+v", p.Rows[i])
		}
		for j, val := range vals {
			c := p.Rows[i].Cells[j]
			if c.ColumnID != want[j].ID || c.Value != val || c.ReadOnly || (val != "" && c.Kind != "text") {
				t.Errorf("cell %d,%d = %+v", i, j, c)
			}
		}
	}
	q := h.request(t, "v")
	q.Row, q.Col = 2, 3
	clipped := h.query(t, q)
	if len(clipped.Rows) != 1 || len(clipped.Columns) != 1 || clipped.Rows[0].ID != "r3" || clipped.Rows[0].Cells[0].ColumnID != "c4" {
		t.Fatalf("clipped %+v", clipped)
	}
	q.Col = 20
	p = h.query(t, q)
	if len(p.Columns) != 0 || len(p.Rows) != 1 || p.Rows[0].Cells == nil || len(p.Rows[0].Cells) != 0 {
		t.Fatalf("empty slice %+v", p)
	}
	h.assertSaved(t, text)
}

func TestTSVAndEmptyFilesRoundTrip(t *testing.T) {
	const text = "n\tcomma\tvalue\n1\ta,b\t\"a\tb\"\n"
	h := openSheet(t, "sample.TSV", text)
	r := h.page(t, "v")
	if r.TotalRows != 1 || r.TotalCols != 3 || r.Rows[0].Cells[1].Value != "a,b" || r.Rows[0].Cells[2].Value != "a\tb" {
		t.Fatalf("tsv %+v", r)
	}
	h.assertSaved(t, text)
	for _, data := range []string{"", "\ufeff", "\n", "plain", "a\r\rb\r", "a,\r\n,\r\n"} {
		h := openSheet(t, "x.csv", data)
		p := h.page(t, "v")
		if len(data) == 0 && (p.TotalCols != 0 || p.TotalRows != 0) {
			t.Fatalf("empty %+v", p)
		}
		h.assertSaved(t, data)
	}
}

func TestUnsupportedInputFallsBackWithoutModel(t *testing.T) {
	for _, text := range []string{"a\nb\"c", "a\n\"b", "a\n\"quoted\"junk", "a\x00", "\xff", "a,\"open\r\n"} {
		h, err := load(t.Context(), "x.csv", text, "edit")
		checkCode(t, err, gp.CodeUnsupported)
		if h.Session != nil {
			t.Fatal("partial model")
		}
	}
	_, err := load(t.Context(), "x.xlsx", "a,b", "edit")
	checkCode(t, err, gp.CodeUnsupported)
}

func (h *harness) send(t testing.TB, view, typ string, payload any) (gp.EventResult, error) {
	t.Helper()
	v := h.view(t, view)
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := gp.EventRequest{SessionID: "s", ViewID: view, ViewVersion: v.ViewVersion, BaseRevision: h.state.Revision, OpID: "op", Type: typ, NodeID: "sheet", Payload: data}
	if typ == "undo" || typ == "redo" {
		req.NodeID = ""
		req.Payload = nil
	}
	r, err := h.Event(t.Context(), req)
	if err == nil {
		h.state = r.State
	}
	return r, err
}

func edit(r, c, v string) gp.GridEdit {
	return gp.GridEdit{RowID: r, ColumnID: c, Kind: "text", Value: v}
}
func batch(edits ...gp.GridEdit) gp.GridEditPayload { return gp.GridEditPayload{Edits: edits} }
func (h *harness) apply(t testing.TB, view, typ string, payload any) gp.EventResult {
	t.Helper()
	r, err := h.send(t, view, typ, payload)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPasteIsOneUndoStepWithLosslessSerialization(t *testing.T) {
	const source = "\ufeffn,\"v\",note,\r\n001,\"002\",\"long\r\nline\",\nsolo\r\n3,4,,"
	h := openSheet(t, "a.csv", source)
	initial := h.state.StateID
	paste := batch(edit("r1", "c2", "003"), edit("r2", "c3", "a,b\"c\r\nz"), edit("r1", "c1", "=2+2"))
	r := h.apply(t, "v", "grid.edit", paste)
	if r.StateID == initial || r.Revision != 1 || !r.CanUndo || r.CanRedo || r.Refresh != "data" || r.ViewVersion != 1 {
		t.Fatalf("paste %+v", r)
	}
	const changed = "\ufeffn,\"v\",note,\r\n=2+2,\"003\",\"long\r\nline\",\nsolo,,\"a,b\"\"c\r\nz\"\r\n3,4,,"
	h.assertSaved(t, changed)
	p := h.page(t, "other")
	if p.Rows[1].Cells[2].Value != "a,b\"c\r\nz" || p.Rows[0].Cells[0].Kind != "text" {
		t.Fatalf("paste %+v", p)
	}
	undo := h.apply(t, "other", "undo", nil)
	if undo.StateID != initial || undo.Revision != 2 || undo.CanUndo || !undo.CanRedo {
		t.Fatalf("undo %+v", undo)
	}
	h.assertSaved(t, source)
	redo := h.apply(t, "v", "redo", nil)
	if redo.StateID != r.StateID || redo.Revision != 3 || !redo.CanUndo || redo.CanRedo {
		t.Fatalf("redo %+v", redo)
	}
	h.assertSaved(t, changed)
	h.apply(t, "v", "undo", nil)
	noop := h.apply(t, "v", "grid.edit", batch(edit("r1", "c2", "002")))
	if !noop.CanRedo || noop.Revision != 4 || noop.StateID != initial {
		t.Fatalf("noop %+v", noop)
	}
	branch := h.apply(t, "v", "grid.edit", batch(edit("r1", "c2", "branch")))
	if branch.CanRedo || branch.StateID == r.StateID || branch.Revision != 5 {
		t.Fatalf("branch %+v", branch)
	}
}

func TestInvalidPasteDoesNotApplyPrefix(t *testing.T) {
	const source = "k,v\na,1\nb,2"
	h := openSheet(t, "x.csv", source)
	first := edit("r2", "c2", "prefix")
	badKind := edit("r1", "c1", "=x")
	badKind.Kind = "formula"
	for _, bad := range []gp.GridEdit{first, edit("r0", "c1", "X"), edit("r01", "c1", "X"), edit("r1", "c+1", "X"), edit("r1", "c3", "X"), edit("r3", "c1", "X"), edit("r1", "c1", "\x00"), badKind} {
		_, err := h.send(t, "v", "grid.edit", batch(first, bad))
		checkCode(t, err, gp.CodeValidation)
		h.assertSaved(t, source)
		if h.page(t, "v").Rows[1].Cells[1].Value != "2" {
			t.Fatal("prefix leaked")
		}
	}
	_, err := h.send(t, "v", "undo", nil)
	checkCode(t, err, gp.CodeValidation)
}

func TestReadOnlyAndStaleInput(t *testing.T) {
	h, err := load(t.Context(), "a.csv", "a,b\r\n1,2", "read")
	if err != nil {
		t.Fatal(err)
	}
	if h.view(t, "v").Root.Props.Editable || !h.page(t, "v").Rows[0].Cells[0].ReadOnly {
		t.Fatal("read-only controls enabled")
	}
	_, err = h.send(t, "v", "grid.edit", batch(edit("r1", "c2", "3")))
	checkCode(t, err, gp.CodeForbidden)
	checkCode(t, h.Session.(gp.FileWriter).Serialize(t.Context(), 0, &strings.Builder{}), gp.CodeForbidden)
	h = openSheet(t, "a.tsv", "a\tb\r\n1\t2")
	q := h.request(t, "v")
	h.apply(t, "v", "grid.edit", batch(edit("r1", "c1", "a,b"), edit("r1", "c2", "c\td")))
	h.assertSaved(t, "a\tb\r\na,b\t\"c\td\"")
	_, err = h.Session.(gp.DataProvider).Query(t.Context(), q)
	checkCode(t, err, gp.CodeStale)
	checkCode(t, h.Session.(gp.FileWriter).Serialize(t.Context(), 0, &strings.Builder{}), gp.CodeStale)
	_, err = h.Event(t.Context(), gp.EventRequest{SessionID: "s", ViewID: "v", ViewVersion: 1, BaseRevision: 0, Type: "undo"})
	checkCode(t, err, gp.CodeStale)
}

func TestHistoryEvictionAndEmptyLastCell(t *testing.T) {
	h := openSheet(t, "one.csv", "v\n1")
	h.apply(t, "v", "grid.edit", batch(edit("r1", "c1", "")))
	h.assertSaved(t, "v\n\"\"")
	for i := 0; i < 270; i++ {
		h.apply(t, "v", "grid.edit", batch(edit("r1", "c1", fmt.Sprint(i))))
	}
	for h.state.CanUndo {
		h.apply(t, "v", "undo", nil)
	}
	if h.state.Revision >= 542 || h.state.StateID == "initial" || !h.state.CanRedo {
		t.Fatalf("history %+v", h.state)
	}
}

func TestSpreadsheetRequiresNegotiatedGrid(t *testing.T) {
	caps := []string{gp.CapabilitySurface, gp.CapabilityNative, gp.CapabilityEditor, gp.CapabilityGrid}
	for i := range caps {
		p := gp.InitParams{ProtocolVersion: 1, HostCapabilities: slices.Delete(slices.Clone(caps), i, i+1)}
		_, err := (handler{}).Initialize(t.Context(), p)
		var rpc *gp.RPCError
		if !errors.As(err, &rpc) || rpc.Code != gp.CodeUnsupported {
			t.Fatalf("started without %s: %v", caps[i], err)
		}
	}
	if _, err := (handler{}).Initialize(t.Context(), gp.InitParams{ProtocolVersion: 1, HostCapabilities: caps}); err != nil {
		t.Fatal(err)
	}
}
