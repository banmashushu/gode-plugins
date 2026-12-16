package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Splices store positions in file order. The IDs issued for new rows and
// columns are never recycled, including after an undo followed by a new edit.
type splice struct {
	id, index int
	insert    bool
}

func (s splice) apply(ids []int, forward bool) []int {
	if s.id == 0 {
		return ids
	}
	if s.insert == forward {
		return slices.Insert(ids, s.index, s.id)
	}
	return slices.Delete(ids, s.index, s.index+1)
}

func (c change) structural() bool { return c.row.id != 0 || c.col.id != 0 || c.header }

func planSplice(ids []int, id, newID int, insert bool, position string) (splice, error) {
	index := slices.Index(ids, id)
	if !insert && index >= 0 {
		return splice{id: id, index: index}, nil
	}
	if !insert || position != "before" && position != "after" || index < 0 && (len(ids) != 0 || id != 0) {
		return splice{}, problem(gp.CodeValidation, "Invalid row or column anchor")
	}
	if index < 0 {
		index = 0
	} else if position == "after" {
		index++
	}
	return splice{id: newID, index: index, insert: true}, nil
}

func (d *sheet) structure(v *view, req gp.EventRequest) (change, error) {
	var in gp.GridStructure
	if json.Unmarshal(req.Payload, &in) != nil || strings.ContainsRune(in.Title, 0) {
		return change{}, problem(gp.CodeValidation, "Invalid row or column payload")
	}
	row, col := parseID(in.RowID, 'r'), parseID(in.ColumnID, 'c')
	if row == 0 && in.RowID != "" || col == 0 && in.ColumnID != "" {
		return change{}, problem(gp.CodeValidation, "Malformed row or column ID")
	}
	var c change
	var err error
	switch req.Type {
	case "grid.insertRow", "grid.deleteRow":
		insert := req.Type == "grid.insertRow"
		if insert && len(d.rows) >= maxRows {
			return change{}, problem(gp.CodeLimit, "Too many rows")
		}
		if row != 0 && !slices.Contains(v.rows(d), row) {
			return change{}, problem(gp.CodeValidation, "Row is not visible")
		}
		c.row, err = planSplice(d.rows, row, d.lastRow+1, insert, in.Position)
		if insert && len(d.cols) == 0 {
			c.col = splice{id: d.lastCol + 1, insert: true}
		}
	case "grid.insertColumn", "grid.deleteColumn":
		insert := req.Type == "grid.insertColumn"
		if insert && len(d.cols) >= maxCols {
			return change{}, problem(gp.CodeLimit, "Too many columns")
		}
		if !insert && len(d.cols) == 1 && len(d.rows) > 0 {
			return change{}, problem(gp.CodeValidation, "Delete rows before removing the last column")
		}
		c.col, err = planSplice(d.cols, col, d.lastCol+1, insert, in.Position)
	case "grid.renameColumn":
		if !slices.Contains(d.cols, col) {
			return change{}, problem(gp.CodeValidation, "Unknown column")
		}
		var raw [1]string
		d.sourceFields(0, []int{col}, raw[:])
		d.replace(&c, coordinate{0, col}, raw[0], in.Title)
		c.header = len(c.cells) > 0
		return c, nil
	default:
		return change{}, problem(gp.CodeUnsupported, "Unsupported grid event")
	}
	if err != nil {
		return change{}, err
	}
	if c.col.insert {
		if in.Title == "" {
			in.Title = "Column " + strconv.Itoa(c.col.id)
		}
		d.replace(&c, coordinate{0, c.col.id}, "", in.Title)
	}
	// Removed overrides stay alive only while the deletion is undoable.
	if c.row.id != 0 && !c.row.insert || c.col.id != 0 && !c.col.insert {
		for r, edits := range d.edited {
			for k, raw := range edits {
				if c.row.id != 0 && c.row.id == r || c.col.id == k {
					c.cells = append(c.cells, patch{coordinate: coordinate{r, k}, before: &raw})
					c.bytes += 64 + len(raw)
				}
			}
		}
	}
	return c, nil
}
