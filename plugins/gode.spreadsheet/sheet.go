package main

import (
	"context"
	"strconv"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type sheet struct {
	session                string
	readOnly               bool
	sep                    byte
	bom, newline, original string
	records                []record // header is record 0
	rows, cols             []int
	lastRow, lastCol       int
	views                  map[string]*view
	revision               uint64
	edited                 map[int]map[int]string
	history                []change
	cursor                 int
	frontier               string
	originalCols           int
	sizeBound              int64
}

func (d *sheet) View(ctx context.Context, req gp.ViewRequest) (gp.ViewResult, error) {
	if err := ctx.Err(); err != nil {
		return gp.ViewResult{}, err
	}
	if req.Revision != d.revision {
		return gp.ViewResult{}, problem(gp.CodeStale, "Stale revision")
	}
	v := d.views[req.ViewID]
	if v == nil {
		v = &view{version: 1}
		d.views[req.ViewID] = v
	}
	return d.controls(v), nil
}

func (d *sheet) Query(ctx context.Context, req gp.RangeRequest) (gp.RangeResult, error) {
	if err := ctx.Err(); err != nil {
		return gp.RangeResult{}, err
	}
	v := d.views[req.ViewID]
	if req.SessionID != d.session || v == nil || req.NodeID != "sheet" {
		return gp.RangeResult{}, problem(gp.CodeExpired, "Unknown spreadsheet view")
	}
	if req.Revision != d.revision || req.ViewVersion != v.version {
		return gp.RangeResult{}, problem(gp.CodeStale, "Stale spreadsheet page")
	}
	if err := gp.ValidateRangeRequest(req); err != nil {
		return gp.RangeResult{}, err
	}
	rows := v.rows(d)
	x, y := min(req.Col, len(d.cols)), min(req.Row, len(rows))
	cols := d.cols[x:min(x+req.Cols, len(d.cols))]
	res := gp.RangeResult{
		SessionID: req.SessionID, ViewID: req.ViewID, NodeID: req.NodeID, Revision: req.Revision, ViewVersion: req.ViewVersion,
		TotalRows: len(rows), TotalCols: len(d.cols), Columns: make([]gp.GridColumn, len(cols)), Rows: make([]gp.GridRow, min(req.Rows, len(rows)-y)),
	}
	scratch := make([]string, len(cols))
	d.fields(0, cols, scratch)
	// Avoid constructing huge escaped JSON for values that cannot fit even
	// before encoding. The SDK enforces the exact encoded page size.
	bytesLeft := gp.MaxGridPageBytes
	for j, col := range cols {
		bytesLeft -= len(scratch[j])
		if bytesLeft < 0 {
			return gp.RangeResult{}, problem(gp.CodeLimit, "Grid header exceeds the page limit")
		}
		res.Columns[j] = gp.GridColumn{ID: "c" + strconv.Itoa(col), Title: value(scratch[j])}
	}
	for i := range res.Rows {
		if err := ctx.Err(); err != nil {
			return gp.RangeResult{}, err
		}
		row := rows[y+i]
		d.fields(row, cols, scratch)
		cells := make([]gp.GridCell, len(cols))
		for j, raw := range scratch {
			bytesLeft -= len(raw)
			if bytesLeft < 0 {
				return gp.RangeResult{}, problem(gp.CodeLimit, "Grid values exceed the page limit")
			}
			cells[j] = gp.GridCell{ColumnID: res.Columns[j].ID, Kind: "text", Value: value(raw), ReadOnly: d.readOnly}
			if cells[j].Value == "" {
				cells[j].Kind = "blank"
			}
		}
		res.Rows[i] = gp.GridRow{ID: "r" + strconv.Itoa(row), Cells: cells}
	}
	return res, ctx.Err()
}

func (d *sheet) Detach(_ context.Context, req gp.DetachRequest) error {
	delete(d.views, req.ViewID)
	return nil
}
func (*sheet) Close(context.Context) error { return nil }
