package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (h *harness) order(t *testing.T, view string, want ...string) {
	t.Helper()
	page := h.page(t, view)
	got := make([]string, len(page.Rows))
	for i, r := range page.Rows {
		got[i] = r.ID
	}
	if !slices.Equal(got, want) || page.TotalRows != len(want) {
		t.Fatalf("%s: row order %v, want %v", view, got, want)
	}
}

func TestSortFilterAreLocalAndEditsTrackIdentity(t *testing.T) {
	const source = "k,q\nZoo,10\nTea,2\nTea,1\nCafé,0"
	h := openSheet(t, "order.csv", source)
	base := h.state
	q := h.request(t, "a")
	h.view(t, "b")
	r := h.apply(t, "a", "grid.sort", gp.GridSort{ColumnID: "c1", Direction: "asc"})
	if r.State != base || r.Refresh != "view" || r.ViewVersion != 2 {
		t.Fatalf("sort %+v", r)
	}
	h.order(t, "a", "r4", "r2", "r3", "r1")
	h.order(t, "b", "r1", "r2", "r3", "r4")
	_, err := h.Session.(gp.DataProvider).Query(t.Context(), q)
	checkCode(t, err, gp.CodeStale)
	r = h.apply(t, "b", "grid.filter", gp.GridFilter{Query: "TEA"})
	if r.State != base || r.ViewVersion != 2 {
		t.Fatalf("filter %+v", r)
	}
	h.order(t, "b", "r2", "r3")
	h.assertSaved(t, source)
	_, err = h.send(t, "b", "grid.edit", batch(edit("r2", "c1", "prefix"), edit("r1", "c2", "hidden")))
	checkCode(t, err, gp.CodeValidation)
	h.assertSaved(t, source)
	r = h.apply(t, "a", "grid.edit", batch(edit("r2", "c1", "Apple")))
	if r.ViewVersion != 3 || r.Refresh != "view" || r.Revision != 1 {
		t.Fatalf("remap %+v", r)
	}
	h.order(t, "a", "r2", "r4", "r3", "r1")
	h.order(t, "b", "r3")
	if h.view(t, "b").ViewVersion != 3 {
		t.Fatal("other filter stayed current")
	}
	h.assertSaved(t, "k,q\nZoo,10\nApple,2\nTea,1\nCafé,0")
	r = h.apply(t, "b", "undo", nil)
	if r.ViewVersion != 4 || r.StateID != base.StateID {
		t.Fatalf("undo %+v", r)
	}
	h.order(t, "b", "r2", "r3")
	h.order(t, "a", "r4", "r2", "r3", "r1")
	r = h.apply(t, "a", "grid.edit", batch(edit("r3", "c2", "3")))
	if r.ViewVersion != 4 || r.Refresh != "data" {
		t.Fatalf("unrelated edit %+v", r)
	}
	h.apply(t, "a", "grid.sort", gp.GridSort{ColumnID: "c2", Direction: "desc"})
	h.order(t, "a", "r3", "r2", "r1", "r4") // lexicographic "2" > "10"
	h.apply(t, "a", "grid.sort", gp.GridSort{ColumnID: "c2", Direction: "none"})
	h.order(t, "a", "r1", "r2", "r3", "r4")
	h.apply(t, "b", "grid.filter", gp.GridFilter{})
	h.order(t, "b", "r1", "r2", "r3", "r4")
}

func TestReadOnlyNavigationAndDetach(t *testing.T) {
	h, err := load(t.Context(), "a.csv", "k,v\ncafé,1\napple,2", "read")
	if err != nil {
		t.Fatal(err)
	}
	v := h.view(t, "v")
	if err := gp.ValidateView(v); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(v.Root.Events, "grid.sort") || !slices.Contains(v.Root.Events, "grid.filter") || slices.Contains(v.Root.Events, "grid.edit") {
		t.Fatalf("events %+v", v.Root.Events)
	}
	h.apply(t, "v", "grid.sort", gp.GridSort{ColumnID: "c2", Direction: "desc"})
	h.apply(t, "v", "grid.filter", gp.GridFilter{Query: "CAFÉ"})
	h.order(t, "v", "r1")
	props := h.view(t, "v").Root.Props
	if props.SortColumn != "c2" || props.SortDirection != "desc" || props.Filter != "CAFÉ" {
		t.Fatalf("props %+v", props)
	}
	q := h.request(t, "v")
	if err := h.Session.(gp.ViewDetacher).Detach(t.Context(), gp.DetachRequest{SessionID: "s", ViewID: "v"}); err != nil {
		t.Fatal(err)
	}
	_, err = h.Session.(gp.DataProvider).Query(t.Context(), q)
	checkCode(t, err, gp.CodeExpired)
	if h.view(t, "v").ViewVersion != 1 || h.view(t, "v").Root.Props.Filter != "" {
		t.Fatal("detached view retained state")
	}
}

func TestCanceledOperationsLeaveStateUntouched(t *testing.T) {
	h := openSheet(t, "x.csv", "x\nabc\nxyz")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := h.Session.(gp.DataProvider).Query(ctx, h.request(t, "v"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("query %v", err)
	}
	_, err = h.Event(ctx, gp.EventRequest{SessionID: "s", ViewID: "v", ViewVersion: 1, NodeID: "sheet", Type: "grid.filter", Payload: []byte(`{"query":"abc"}`)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("filter %v", err)
	}
	h.order(t, "v", "r1", "r2")
	for _, p := range []gp.GridSort{{ColumnID: "c22", Direction: "asc"}, {ColumnID: "c1", Direction: "sideways"}} {
		_, err = h.send(t, "v", "grid.sort", p)
		checkCode(t, err, gp.CodeValidation)
	}
}
