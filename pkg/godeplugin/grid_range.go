package godeplugin

import (
	"encoding/json"
	"unicode/utf8"
)

// HasGrid reports whether a validated native tree requires ui.grid/1.
func HasGrid(root *Node) bool {
	if root == nil {
		return false
	}
	if root.Type == "grid" {
		return true
	}
	for i := range root.Children {
		if HasGrid(&root.Children[i]) {
			return true
		}
	}
	return false
}

// ValidateGridQuery checks a query against the current, validated control
// tree. The caller must also verify the session and both versions.
func ValidateGridQuery(root *Node, req RangeRequest) error {
	if err := ValidateRangeRequest(req); err != nil {
		return err
	}
	n := findControl(root, req.NodeID)
	if n == nil || n.Type != "grid" {
		return viewError(CodeForbidden, "Query requires an active grid")
	}
	return nil
}

// ValidateRangeRequest checks all dimensions before providers do any
// indexing. Both the positions and the exclusive ends must be safe integers.
func ValidateRangeRequest(req RangeRequest) error {
	if !ValidSurfaceID(req.SessionID) || !ValidSurfaceID(req.ViewID) || !ValidSurfaceID(req.NodeID) ||
		req.ViewVersion == 0 || req.ViewVersion > 1<<53-1 || req.Revision > 1<<53-1 ||
		req.Row < 0 || req.Col < 0 || req.Rows < 1 || req.Cols < 1 {
		return viewError(CodeValidation, "Invalid grid range or identity")
	}
	limit := min(uint64(^uint(0)>>1), 1<<53-1)
	if req.Rows > MaxGridRows || req.Cols > MaxGridCols ||
		uint64(req.Row)+uint64(req.Rows) > limit || uint64(req.Col)+uint64(req.Cols) > limit {
		return viewError(CodeLimit, "Grid range exceeds limit")
	}
	return nil
}

// ValidateRangeResult validates an in-memory page, including the size of
// its encoded form. Receivers can use DecodeRangeResult to avoid re-encoding.
func ValidateRangeResult(req RangeRequest, res RangeResult) error {
	if err := validateGridPage(req, res); err != nil {
		return err
	}
	data, err := json.Marshal(res)
	if err != nil {
		return viewError(CodeValidation, "Invalid grid encoding")
	}
	if len(data) > MaxGridPageBytes {
		return viewError(CodeLimit, "Grid page exceeds 2 MiB")
	}
	return nil
}

// DecodeRangeResult checks the original wire size and validates the entire
// page against the request before returning any data.
func DecodeRangeResult(req RangeRequest, raw []byte) (RangeResult, error) {
	var res RangeResult
	if err := res.UnmarshalJSON(raw); err != nil {
		return RangeResult{}, err
	}
	if err := validateGridPage(req, res); err != nil {
		return RangeResult{}, err
	}
	return res, nil
}

func validateGridPage(req RangeRequest, res RangeResult) error {
	if err := ValidateRangeRequest(req); err != nil {
		return err
	}
	if req.SessionID != res.SessionID || req.ViewID != res.ViewID || req.NodeID != res.NodeID ||
		req.Revision != res.Revision || req.ViewVersion != res.ViewVersion {
		return viewError(CodeStale, "Grid response does not match request")
	}
	if uint64(res.TotalRows) > 1<<53-1 || uint64(res.TotalCols) > 1<<53-1 {
		return viewError(CodeValidation, "Invalid grid dimensions")
	}
	if len(res.Rows) > MaxGridRows || len(res.Columns) > MaxGridCols {
		return viewError(CodeLimit, "Grid page exceeds dimensions")
	}
	rows := min(req.Rows, max(0, res.TotalRows-req.Row))
	cols := min(req.Cols, max(0, res.TotalCols-req.Col))
	if res.Rows == nil || res.Columns == nil || len(res.Rows) != rows || len(res.Columns) != cols {
		return viewError(CodeValidation, "Grid page dimensions do not match requested range")
	}
	// Avoid allocating an enormous encoded page when a provider returns
	// very long strings. Escaping and JSON overhead are checked separately.
	remaining := MaxGridPageBytes
	columns := make(map[string]bool, cols)
	for i, column := range res.Columns {
		remaining -= len(column.Title)
		if remaining < 0 {
			return viewError(CodeLimit, "Grid page exceeds 2 MiB")
		}
		if !ValidSurfaceID(column.ID) || columns[column.ID] || !utf8.ValidString(column.Title) {
			return viewError(CodeValidation, "Invalid or duplicate grid column at %d", i)
		}
		columns[column.ID] = true
	}
	seen := make(map[string]bool, rows)
	for i, row := range res.Rows {
		if len(row.Cells) > MaxGridCols {
			return viewError(CodeLimit, "Grid page exceeds dimensions")
		}
		if !ValidSurfaceID(row.ID) || seen[row.ID] || row.Cells == nil || len(row.Cells) != cols {
			return viewError(CodeValidation, "Invalid or duplicate grid row at %d", i)
		}
		seen[row.ID] = true
		for j, cell := range row.Cells {
			remaining -= len(cell.ColumnID) + len(cell.Value) + len(cell.Display) + len(cell.Tip)
			if remaining < 0 {
				return viewError(CodeLimit, "Grid page exceeds 2 MiB")
			}
			if cell.ColumnID != res.Columns[j].ID || !validGridKind(cell.Kind) || !validTone(cell.Tone) ||
				!utf8.ValidString(cell.Value) || !utf8.ValidString(cell.Display) || !utf8.ValidString(cell.Tip) {
				return viewError(CodeValidation, "Invalid grid cell at row %d, column %d", i, j)
			}
		}
	}
	return nil
}

func validGridKind(kind string) bool {
	switch kind {
	case "blank", "text", "number", "boolean", "date", "formula":
		return true
	}
	return false
}
