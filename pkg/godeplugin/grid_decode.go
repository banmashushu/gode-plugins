package godeplugin

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"unicode/utf8"
)

// UnmarshalJSON requires all identity, size and data fields, including
// empty strings and zeroes. Missing cell data must never become editable
// blanks. Stream arrays so a small page of malformed objects cannot make
// the decoder allocate hundreds of thousands of rows or cells.
func (r *RangeResult) UnmarshalJSON(data []byte) error {
	if len(data) > MaxGridPageBytes {
		return viewError(CodeLimit, "Grid page exceeds 2 MiB")
	}
	if !utf8.Valid(data) {
		return viewError(CodeValidation, "Grid page is not UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var page RangeResult
	columns := func() error {
		return gridArray(d, &page.Columns, MaxGridCols, func(c *GridColumn) error {
			return gridFields{{"id", &c.ID}, {"title", &c.Title}}.read(d, 2)
		})
	}
	rows := func() error {
		return gridArray(d, &page.Rows, MaxGridRows, func(row *GridRow) error {
			cells := func() error {
				return gridArray(d, &row.Cells, MaxGridCols, func(c *GridCell) error {
					return gridFields{
						{"columnId", &c.ColumnID}, {"kind", &c.Kind}, {"value", &c.Value},
						{"display", &c.Display}, {"readOnly", &c.ReadOnly}, {"tone", &c.Tone}, {"tip", &c.Tip},
					}.read(d, 3)
				})
			}
			return gridFields{{"id", &row.ID}, {"cells", cells}}.read(d, 2)
		})
	}
	fields := gridFields{
		{"sessionId", &page.SessionID}, {"viewId", &page.ViewID}, {"nodeId", &page.NodeID},
		{"revision", &page.Revision}, {"viewVersion", &page.ViewVersion},
		{"totalRows", &page.TotalRows}, {"totalCols", &page.TotalCols},
		{"columns", columns}, {"rows", rows},
	}
	if err := fields.read(d, len(fields)); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return viewError(CodeValidation, "Trailing grid page data")
	}
	*r = page
	return nil
}

func gridArray[T any](d *json.Decoder, out *[]T, limit int, read func(*T) error) error {
	if !gridToken(d, json.Delim('[')) {
		return viewError(CodeValidation, "Missing grid array")
	}
	result := make([]T, 0, min(8, limit))
	for d.More() {
		if len(result) >= limit {
			return viewError(CodeLimit, "Grid page exceeds dimensions")
		}
		var zero T
		result = append(result, zero)
		if err := read(&result[len(result)-1]); err != nil {
			return err
		}
	}
	if !gridToken(d, json.Delim(']')) {
		return viewError(CodeValidation, "Malformed grid array")
	}
	*out = result
	return nil
}

func gridToken(d *json.Decoder, want json.Token) bool {
	t, err := d.Token()
	return err == nil && t == want
}

// The default decoder accepts duplicate keys, case-insensitive aliases
// and nulls. Never let a later key silently replace a cell or edit target.
type gridFields []struct {
	name string
	dst  any
}

// The first required fields must be present, in any wire order. The bitmap
// tracks duplicate keys without allocating a map for each cell.
func (fields gridFields) read(d *json.Decoder, required int) error {
	if !gridToken(d, json.Delim('{')) {
		return viewError(CodeValidation, "Expected grid object")
	}
	seen := 0
	for d.More() {
		key, err := d.Token()
		i := 0
		for i < len(fields) && fields[i].name != key {
			i++
		}
		if err != nil || i == len(fields) || seen&(1<<i) != 0 {
			return viewError(CodeValidation, "Invalid or duplicate grid field")
		}
		seen |= 1 << i
		if read, ok := fields[i].dst.(func() error); ok {
			if err := read(); err != nil {
				return err
			}
			continue
		}
		token, err := d.Token()
		var ok bool
		switch value := fields[i].dst.(type) {
		case *string:
			*value, ok = token.(string)
		case *bool:
			*value, ok = token.(bool)
		case *uint64:
			var x json.Number
			x, ok = token.(json.Number)
			*value, err = strconv.ParseUint(string(x), 10, 64)
		case *int:
			var x json.Number
			x, ok = token.(json.Number)
			*value, err = strconv.Atoi(string(x))
		}
		if !ok || err != nil {
			return viewError(CodeValidation, "Invalid grid field %q", key)
		}
	}
	mask := (1 << required) - 1
	if !gridToken(d, json.Delim('}')) || seen&mask != mask {
		return viewError(CodeValidation, "Incomplete grid object")
	}
	return nil
}
