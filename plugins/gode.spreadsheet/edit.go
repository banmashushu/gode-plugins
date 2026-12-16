package main

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type coordinate struct{ row, col int }
type patch struct {
	coordinate
	before, after *string // nil uses the exact original field
}

type change struct {
	id                    string
	cells                 []patch
	bytes                 int
	row, col              splice
	header                bool
	beforeSize, afterSize int64
}

func (d *sheet) state() gp.State {
	id := d.frontier
	if d.cursor != 0 {
		id = d.history[d.cursor-1].id
	}
	return gp.State{StateID: id, Revision: d.revision, CanUndo: d.cursor > 0, CanRedo: d.cursor < len(d.history)}
}

// Evict whole actions only. The new frontier still has its own identity, so
// undo can never mark an unrelated state as the originally saved version.
func (d *sheet) push(c change) {
	c.id = "state" + strconv.FormatUint(d.revision+1, 10)
	clear(d.history[d.cursor:])
	d.history = append(d.history[:d.cursor], c)
	size := 0
	for i := len(d.history) - 1; i >= 0; i-- {
		size += d.history[i].bytes
		if size > 8<<20 && i < len(d.history)-1 || len(d.history)-i > 256 {
			d.frontier = d.history[i].id
			clear(d.history[:i+1])
			d.history = d.history[i+1:]
			break
		}
	}
	d.cursor = len(d.history)
}

func (d *sheet) apply(c change, forward bool) {
	d.rows = c.row.apply(d.rows, forward)
	d.cols = c.col.apply(d.cols, forward)
	for _, p := range c.cells {
		raw := p.after
		if !forward {
			raw = p.before
		}
		row := d.edited[p.row]
		if raw == nil {
			delete(row, p.col)
			if len(row) == 0 {
				delete(d.edited, p.row)
			}
			continue
		}
		if row == nil {
			row = make(map[int]string)
			d.edited[p.row] = row
		}
		row[p.col] = *raw
	}
}

// Reject aliases such as r01 and c+1 as well as zero (the hidden header).
func parseID(s string, kind byte) int {
	if len(s) < 2 || s[0] != kind || s[1] < '1' || s[1] > '9' {
		return 0
	}
	id, err := strconv.Atoi(s[1:])
	if err != nil {
		return 0
	}
	return id
}

func membership(ids []int, checks int) func(int) bool {
	if checks <= 16 {
		return func(id int) bool { return slices.Contains(ids, id) }
	}
	set := make(map[int]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return func(id int) bool { return set[id] }
}

func (d *sheet) replace(c *change, at coordinate, original, newValue string) {
	p := patch{coordinate: at}
	current := original
	if before, ok := d.edited[at.row][at.col]; ok {
		p.before = &before
		current = before
	}
	if value(current) == newValue {
		return
	}
	if value(original) != newValue {
		after := d.encode(newValue, original)
		p.after = &after
		c.bytes += len(after)
	} else {
		// Restoring source text can grow a previously shortened field.
		c.bytes += len(original)
	}
	if p.before != nil {
		c.bytes += len(*p.before)
	}
	c.bytes += 64
	c.cells = append(c.cells, p)
}

// Group the paste by stable row ID. Read each affected source record once
// even for a large horizontal paste. No data changes during validation.
func (d *sheet) paste(ctx context.Context, rows []int, payload json.RawMessage) (change, error) {
	var data gp.GridEditPayload
	if err := json.Unmarshal(payload, &data); err != nil || len(data.Edits) == 0 {
		return change{}, problem(gp.CodeValidation, "Invalid paste")
	}
	if len(data.Edits) > gp.MaxGridEdits || len(payload) > gp.MaxGridPageBytes {
		return change{}, problem(gp.CodeLimit, "Paste too large")
	}
	hasRow, hasCol := membership(rows, len(data.Edits)), membership(d.cols, len(data.Edits))
	seen := make(map[coordinate]bool, len(data.Edits))
	byRow := make(map[int][]int)
	for i, e := range data.Edits {
		p := coordinate{parseID(e.RowID, 'r'), parseID(e.ColumnID, 'c')}
		if !hasRow(p.row) || !hasCol(p.col) || seen[p] || e.Kind != "text" && !(e.Kind == "blank" && e.Value == "") || strings.ContainsRune(e.Value, 0) {
			return change{}, problem(gp.CodeValidation, "Invalid address, duplicate or non-text value at edit %d (%s, %s)", i+1, e.RowID, e.ColumnID)
		}
		seen[p] = true
		byRow[p.row] = append(byRow[p.row], i)
	}
	var c change
	var cols []int
	var fields []string
	for row, indices := range byRow {
		if err := ctx.Err(); err != nil {
			return change{}, err
		}
		slices.SortFunc(indices, func(i, j int) int { return parseID(data.Edits[i].ColumnID, 'c') - parseID(data.Edits[j].ColumnID, 'c') })
		cols = cols[:0]
		for _, i := range indices {
			cols = append(cols, parseID(data.Edits[i].ColumnID, 'c'))
		}
		fields = slices.Grow(fields[:0], len(cols))[:len(cols)]
		d.sourceFields(row, cols, fields)
		for j, i := range indices {
			d.replace(&c, coordinate{row, cols[j]}, fields[j], data.Edits[i].Value)
		}
	}
	return c, nil
}

func (d *sheet) Event(ctx context.Context, req gp.EventRequest) (gp.EventResult, error) {
	if err := ctx.Err(); err != nil {
		return gp.EventResult{}, err
	}
	v := d.views[req.ViewID]
	if v == nil || req.SessionID != d.session {
		return gp.EventResult{}, problem(gp.CodeExpired, "Unknown spreadsheet view")
	}
	if req.BaseRevision != d.revision || req.ViewVersion != v.version {
		return gp.EventResult{}, problem(gp.CodeStale, "Stale spreadsheet view")
	}
	result := func(refresh string) gp.EventResult {
		return gp.EventResult{State: d.state(), OpID: req.OpID, Refresh: refresh, ViewVersion: v.version}
	}
	if req.Type != "undo" && req.Type != "redo" && req.NodeID != "sheet" {
		return gp.EventResult{}, problem(gp.CodeValidation, "Invalid grid node")
	}
	if req.Type == "grid.filter" || req.Type == "grid.sort" {
		if err := d.navigate(ctx, v, req); err != nil {
			return gp.EventResult{}, err
		}
		return result("view"), nil
	}
	if d.readOnly {
		return gp.EventResult{}, problem(gp.CodeForbidden, "Read-only spreadsheet")
	}
	var c change
	switch req.Type {
	case "undo":
		if d.cursor == 0 {
			return gp.EventResult{}, problem(gp.CodeValidation, "Nothing to undo")
		}
		c = d.history[d.cursor-1]
	case "redo":
		if d.cursor == len(d.history) {
			return gp.EventResult{}, problem(gp.CodeValidation, "Nothing to redo")
		}
		c = d.history[d.cursor]
	case "grid.edit":
		var err error
		c, err = d.paste(ctx, v.rows(d), req.Payload)
		if err != nil {
			return gp.EventResult{}, err
		}
		if len(c.cells) == 0 {
			return result("none"), nil
		}
	default:
		var err error
		c, err = d.structure(v, req)
		if err != nil {
			return gp.EventResult{}, err
		}
		if !c.structural() {
			return result("none"), nil
		}
	}
	if err := ctx.Err(); err != nil {
		return gp.EventResult{}, err
	}
	d.apply(c, req.Type != "undo")
	if c.id == "" {
		if err := d.measure(ctx, &c); err != nil {
			d.apply(c, false)
			return gp.EventResult{}, err
		}
	}
	if err := d.remap(ctx, c); err != nil {
		d.apply(c, req.Type == "undo")
		return gp.EventResult{}, err
	}
	switch req.Type {
	case "undo":
		d.cursor--
		d.sizeBound = c.beforeSize
	case "redo":
		d.cursor++
		d.sizeBound = c.afterSize
	default:
		d.sizeBound = c.afterSize
		d.lastRow = max(d.lastRow, c.row.id)
		d.lastCol = max(d.lastCol, c.col.id)
		d.push(c)
	}
	d.revision++
	if v.version != req.ViewVersion {
		return result("view"), nil
	}
	return result("data"), nil
}
