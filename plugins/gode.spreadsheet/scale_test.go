package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func sparseData() string {
	var data strings.Builder
	data.Grow(11 << 20)
	gap := strings.Repeat(",", 99)
	data.WriteString("id" + gap + "qty\n")
	for i := 1; i <= 100000; i++ {
		data.WriteString(strconv.Itoa(i))
		data.WriteString(gap)
		data.WriteString("01\n")
	}
	return data.String()
}

func TestSparseTableConcurrentQueries(t *testing.T) {
	h := openSheet(t, "sparse.csv", sparseData())
	req := h.request(t, "v")
	req.Cols, req.Rows = 12, 50
	provider := h.Session.(gp.DataProvider)
	var wg sync.WaitGroup
	for worker := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := req
			for i := worker; i < 240; i += 2 {
				q.Row = (i * 419) % 100000
				q.Col = worker * 88
				p, err := provider.Query(t.Context(), q)
				if err != nil {
					t.Error(err)
					return
				}
				if len(p.Columns) != q.Cols || p.TotalRows != 100000 || p.TotalCols != 100 || p.Rows[0].ID != "r"+strconv.Itoa(q.Row+1) {
					t.Errorf("incorrect page for %+v", q)
					return
				}
				for j, r := range p.Rows {
					if len(r.Cells) != 12 || (worker == 0 && r.Cells[0].Value != strconv.Itoa(q.Row+j+1)) || (worker == 1 && r.Cells[11].Value != "01") {
						t.Errorf("incorrect row for %+v", q)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	h.apply(t, "v", "grid.edit", batch(edit("r100000", "c100", "000002")))
	req.Revision = h.state.Revision
	req.Row, req.Col = 99999, 99
	p := h.query(t, req)
	if len(p.Rows) != 1 || len(p.Columns) != 1 || p.Rows[0].Cells[0].Value != "000002" {
		t.Fatal("last cell was lost")
	}
}

func TestRaggedExpansionLimitIsAtomic(t *testing.T) {
	// A tiny source and a valid sub-2 MiB payload can require over 64 MiB
	// of separators. Do not accept a document the SDK cannot save.
	source := strings.Repeat(",", 16383) + "\n" + strings.Repeat("x\n", 4100)
	h := openSheet(t, "wide.csv", source)
	edits := make([]gp.GridEdit, 4100)
	for i := range edits {
		edits[i] = edit(fmt.Sprintf("r%d", i+1), "c16384", "y")
	}
	_, err := h.send(t, "v", "grid.edit", batch(edits...))
	checkCode(t, err, gp.CodeLimit)
	h.assertSaved(t, source)
	_, err = h.send(t, "v", "grid.insertColumn", gp.GridStructure{ColumnID: "c16384", Position: "after"})
	checkCode(t, err, gp.CodeLimit)
	h.apply(t, "v", "grid.edit", batch(edits[0]))
	if h.state.Revision != 1 {
		t.Fatal("failed edit entered history")
	}
}

func TestOversizedFieldIsNeverTruncated(t *testing.T) {
	source := "name\n" + strings.Repeat("x", gp.MaxGridPageBytes+1)
	h := openSheet(t, "large.csv", source)
	q := h.request(t, "v")
	_, err := h.Session.(gp.DataProvider).Query(t.Context(), q)
	checkCode(t, err, gp.CodeLimit)
	h.assertSaved(t, source)
}

func BenchmarkSparse(b *testing.B) {
	data := sparseData()
	b.Run("Open", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			h, err := load(b.Context(), "sparse.csv", data, "edit")
			if err != nil {
				b.Fatal(err)
			}
			if err := h.Close(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
	h := openSheet(b, "sparse.csv", data)
	q := h.request(b, "v")
	provider := h.Session.(gp.DataProvider)
	b.Run("Page50x12", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		times := make([]time.Duration, 0, 240)
		for b.Loop() {
			q.Row, q.Col = (i*419)%100000, (i*7)%89
			start := time.Now()
			p, err := provider.Query(b.Context(), q)
			if err != nil || len(p.Rows) == 0 {
				b.Fatalf("page %d: %v", i, err)
			}
			if i < 240 {
				times = append(times, time.Since(start))
			}
			i++
		}
		slices.Sort(times)
		if len(times) >= 240 {
			b.ReportMetric(float64(times[227].Nanoseconds())/1e3, "p95-µs")
			b.ReportMetric(float64(times[239].Nanoseconds())/1e3, "max-µs")
		}
	})
	h.apply(b, "v", "grid.edit", batch(edit("r99999", "c100", "07")))
	b.Run("SaveEdited", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			if err := h.Session.(gp.FileWriter).Serialize(b.Context(), h.state.Revision, io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestDeletingColumnAccountsForQuotedBlankRows(t *testing.T) {
	h := openSheet(t, "mixed.csv", "h,d\r"+strings.Repeat(",\nx\r", 32))
	h.apply(t, "v", "grid.deleteColumn", gp.GridStructure{ColumnID: "c2"})
	var out strings.Builder
	d := h.Session.(*sheet)
	if err := d.Serialize(t.Context(), h.state.Revision, &out); err != nil {
		t.Fatal(err)
	}
	if want := "h\r" + strings.Repeat("\"\"\nx\r", 32); out.String() != want {
		t.Fatalf("saved %q, want %q", out.String(), want)
	}
	if int64(out.Len()) > d.sizeBound {
		t.Fatalf("encoded %d bytes, staged bound %d", out.Len(), d.sizeBound)
	}
}

func wideRagged(t testing.TB, short int) *harness {
	t.Helper()
	gap := strings.Repeat(",", 16383)
	text := "label" + gap + "sort\nkeep" + gap + "z\n" + strings.Repeat("keep\n", short) + "skip\n"
	return openSheet(t, "ragged.csv", text)
}

func TestWideRaggedFilterSortAndColumnDeletion(t *testing.T) {
	const short = 200000
	h := wideRagged(t, short)
	h.apply(t, "v", "grid.sort", gp.GridSort{ColumnID: "c16384", Direction: "asc"})
	// Exercise the same five-second event budget as the grid SDK. Reading
	// all missing suffixes would visit over 3.2 billion nonexistent cells.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := h.Event(ctx, gp.EventRequest{SessionID: "s", ViewID: "v", ViewVersion: 2, BaseRevision: 0, NodeID: "sheet", Type: "grid.filter", Payload: []byte(`{"query":"keep"}`)})
	if err != nil {
		t.Fatal(err)
	}
	h.state = r.State
	p := h.page(t, "v")
	if p.TotalRows != short+1 || p.Rows[0].ID != "r2" {
		t.Fatalf("missing keys sorted incorrectly, first %s, rows %d", p.Rows[0].ID, p.TotalRows)
	}
	h.apply(t, "v", "grid.deleteColumn", gp.GridStructure{ColumnID: "c2"})
	h.apply(t, "v", "grid.edit", batch(edit("r3", "c16384", "a")))
	q := h.request(t, "v")
	q.Row, q.Col = short-1, 16382
	p = h.query(t, q)
	if len(p.Rows) != 2 || p.Rows[0].ID != "r3" || p.Rows[0].Cells[0].Value != "a" || p.Rows[1].ID != "r1" {
		t.Fatalf("edited tail %+v", p.Rows)
	}
	gap := strings.Repeat(",", 16382)
	h.assertSaved(t, "label"+gap+"sort\nkeep"+gap+"z\nkeep\nkeep"+gap+"a\n"+strings.Repeat("keep\n", short-2)+"skip\n")
}

func BenchmarkWideRagged(b *testing.B) {
	h := wideRagged(b, 10000)
	h.apply(b, "v", "grid.deleteColumn", gp.GridStructure{ColumnID: "c2"})
	b.Run("Filter", func(b *testing.B) {
		for b.Loop() {
			h.apply(b, "v", "grid.filter", gp.GridFilter{Query: "keep"})
		}
	})
	b.Run("Save", func(b *testing.B) {
		for b.Loop() {
			if err := h.Session.(gp.FileWriter).Serialize(b.Context(), h.state.Revision, io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
}
