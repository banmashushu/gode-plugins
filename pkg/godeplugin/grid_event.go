package godeplugin

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"unicode/utf8"
)

func gridViewEvent(typ string) bool {
	return typ == "grid.sort" || typ == "grid.filter"
}

func validateGridControl(n *Node) error {
	p := n.Props
	sorted := p.SortDirection == "asc" || p.SortDirection == "desc"
	if sorted && !ValidSurfaceID(p.SortColumn) ||
		!sorted && (p.SortColumn != "" || p.SortDirection != "" && p.SortDirection != "none") ||
		p.ReadOnly && p.Editable || !utf8.ValidString(p.Filter) {
		return viewError(CodeValidation, "Invalid grid properties on %s", n.ID)
	}
	for i, event := range n.Events {
		if slices.Contains(n.Events[:i], event) {
			return viewError(CodeValidation, "Duplicate grid event on %s", n.ID)
		}
		switch event {
		case "grid.sort", "grid.filter":
		case "grid.edit", "grid.insertRow", "grid.deleteRow", "grid.insertColumn", "grid.deleteColumn", "grid.renameColumn":
			if !p.Editable {
				return viewError(CodeValidation, "Mutation declared on non-editable grid %s", n.ID)
			}
		default:
			return viewError(CodeValidation, "Unknown grid event on %s", n.ID)
		}
	}
	return nil
}

func validateGridEvent(n *Node, event EventRequest) error {
	if !gridViewEvent(event.Type) && (!n.Props.Editable || n.Props.ReadOnly) {
		return viewError(CodeForbidden, "Grid is read-only")
	}
	invalid := viewError(CodeValidation, "Invalid %s payload for %s", event.Type, n.ID)
	if !utf8.Valid(event.Payload) {
		return invalid
	}
	d := json.NewDecoder(bytes.NewReader(event.Payload))
	if event.Type == "grid.edit" {
		return validateGridEdits(d)
	}
	var id, position, title string
	var err error
	switch event.Type {
	case "grid.sort":
		var direction string
		err = gridFields{{"columnId", &id}, {"direction", &direction}}.read(d, 2)
		if !ValidSurfaceID(id) || direction != "asc" && direction != "desc" && direction != "none" {
			return invalid
		}
	case "grid.filter":
		var query string
		err = gridFields{{"query", &query}}.read(d, 1)
	case "grid.insertRow", "grid.insertColumn":
		if event.Type == "grid.insertRow" {
			err = gridFields{{"position", &position}, {"rowId", &id}}.read(d, 1)
		} else {
			err = gridFields{{"position", &position}, {"columnId", &id}, {"title", &title}}.read(d, 1)
		}
		// Only the provider knows whether an empty anchor is meaningful.
		if id != "" && !ValidSurfaceID(id) || position != "before" && position != "after" {
			return invalid
		}
	case "grid.deleteRow", "grid.deleteColumn", "grid.renameColumn":
		switch event.Type {
		case "grid.deleteRow":
			err = gridFields{{"rowId", &id}}.read(d, 1)
		case "grid.deleteColumn":
			err = gridFields{{"columnId", &id}}.read(d, 1)
		case "grid.renameColumn":
			err = gridFields{{"columnId", &id}, {"title", &title}}.read(d, 1)
		}
		if !ValidSurfaceID(id) {
			return invalid
		}
	default:
		return invalid
	}
	if _, end := d.Token(); err != nil || end != io.EOF {
		return invalid
	}
	return nil
}

// Stream edits so even an array of tiny malformed cells cannot cause an
// unbounded slice allocation before the count limit is enforced.
func validateGridEdits(d *json.Decoder) error {
	if !gridToken(d, json.Delim('{')) || !gridToken(d, "edits") || !gridToken(d, json.Delim('[')) {
		return viewError(CodeValidation, "Expected a grid edits array")
	}
	seen := make(map[[2]string]bool)
	for d.More() {
		if len(seen) >= MaxGridEdits {
			return viewError(CodeLimit, "Grid edit exceeds %d cells", MaxGridEdits)
		}
		var edit GridEdit
		err := gridFields{
			{"rowId", &edit.RowID}, {"columnId", &edit.ColumnID}, {"kind", &edit.Kind}, {"value", &edit.Value},
		}.read(d, 4)
		key := [2]string{edit.RowID, edit.ColumnID}
		if err != nil || !ValidSurfaceID(edit.RowID) || !ValidSurfaceID(edit.ColumnID) || !validGridKind(edit.Kind) || seen[key] {
			return viewError(CodeValidation, "Invalid or duplicate grid edit at index %d", len(seen))
		}
		seen[key] = true
	}
	if len(seen) == 0 || !gridToken(d, json.Delim(']')) || !gridToken(d, json.Delim('}')) {
		return viewError(CodeValidation, "Invalid or empty grid edit batch")
	}
	if _, err := d.Token(); err != io.EOF {
		return viewError(CodeValidation, "Trailing grid edit data")
	}
	return nil
}
