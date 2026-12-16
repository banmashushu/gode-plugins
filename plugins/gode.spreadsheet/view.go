package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Views own only a projection of stable row IDs. The default projection
// shares the document's order. Save and undo never depend on a split.
type view struct {
	version uint64
	sort    gp.GridSort
	filter  string
	order   []int
}

func (v *view) rows(d *sheet) []int {
	if v.order == nil {
		return d.rows
	}
	return v.order
}

func (d *sheet) controls(v *view) gp.ViewResult {
	root := &gp.Node{ID: "sheet", Type: "grid", Props: gp.NodeProps{
		Editable: !d.readOnly, SortColumn: v.sort.ColumnID, SortDirection: v.sort.Direction, Filter: v.filter,
	}, Events: []string{"grid.sort", "grid.filter"}}
	if !d.readOnly {
		root.Events = append(root.Events, "grid.edit", "grid.insertRow", "grid.deleteRow", "grid.insertColumn", "grid.deleteColumn", "grid.renameColumn")
	}
	return gp.ViewResult{Revision: d.revision, ViewVersion: v.version, Root: root}
}

func (d *sheet) navigate(ctx context.Context, v *view, req gp.EventRequest) error {
	next := *v
	if req.Type == "grid.sort" {
		var sort gp.GridSort
		if json.Unmarshal(req.Payload, &sort) != nil || !slices.Contains(d.cols, parseID(sort.ColumnID, 'c')) {
			return problem(gp.CodeValidation, "Unknown sort column")
		}
		switch sort.Direction {
		case "asc", "desc":
			next.sort = sort
		case "none":
			next.sort = gp.GridSort{}
		default:
			return problem(gp.CodeValidation, "Invalid sort direction")
		}
	} else {
		var filter gp.GridFilter
		if json.Unmarshal(req.Payload, &filter) != nil {
			return problem(gp.CodeValidation, "Invalid filter")
		}
		next.filter = filter.Query
	}
	next.version++
	if err := gp.ValidateView(d.controls(&next)); err != nil {
		return err
	}
	if err := d.project(ctx, &next); err != nil {
		return err
	}
	*v = next
	return nil
}

// Recompute affected splits after staging an edit. Commit the new mappings
// together only if every one completed successfully. A different projection
// invalidates coordinate-based page requests even when a split is inactive.
func (d *sheet) remap(ctx context.Context, c change) error {
	pending := make(map[*view]view)
	for _, v := range d.views {
		col := parseID(v.sort.ColumnID, 'c')
		if !c.structural() && v.filter == "" && (col == 0 || !slices.ContainsFunc(c.cells, func(p patch) bool { return p.col == col })) {
			continue
		}
		next := *v
		if col != 0 && !slices.Contains(d.cols, col) {
			next.sort = gp.GridSort{}
		}
		if err := d.project(ctx, &next); err != nil {
			return err
		}
		if c.structural() || !slices.Equal(next.order, v.order) {
			next.version++
			pending[v] = next
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for v, next := range pending {
		*v = next
	}
	return nil
}

func (d *sheet) project(ctx context.Context, v *view) error {
	if v.filter == "" && v.sort.ColumnID == "" {
		v.order = nil
		return ctx.Err()
	}
	type key struct {
		row   int
		value string
	}
	var keys []key
	filter := strings.ToLower(v.filter)
	cols := d.cols
	sortCol := parseID(v.sort.ColumnID, 'c')
	if sortCol != 0 {
		keys = make([]key, 0, len(d.rows))
		if filter == "" {
			cols = []int{sortCol}
		}
	}
	sortIndex := slices.Index(cols, sortCol)
	var rowWidth func(int) int
	if filter != "" {
		rowWidth = d.rowWidths(false)
	}
	fields := make([]string, len(cols))
	order := make([]int, 0, len(d.rows))
	for _, row := range d.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := len(cols)
		if rowWidth != nil {
			n = rowWidth(row)
		}
		d.fields(row, cols[:n], fields[:n])
		if filter != "" && !slices.ContainsFunc(fields[:n], func(raw string) bool {
			return raw != "" && strings.Contains(strings.ToLower(value(raw)), filter)
		}) {
			continue
		}
		if sortIndex < 0 {
			order = append(order, row)
		} else {
			var sortValue string
			if sortIndex < n {
				sortValue = value(fields[sortIndex])
			}
			keys = append(keys, key{row, sortValue})
		}
	}
	if sortIndex >= 0 {
		slices.SortStableFunc(keys, func(a, b key) int {
			if v.sort.Direction == "desc" {
				return strings.Compare(b.value, a.value)
			}
			return strings.Compare(a.value, b.value)
		})
		for _, k := range keys {
			order = append(order, k.row)
		}
	}
	v.order = order
	return ctx.Err()
}
