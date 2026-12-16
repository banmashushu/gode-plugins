package godeplugin

import "context"

const (
	MethodSurfaceQuery = "surface/query"
	MaxGridRows        = 200
	MaxGridCols        = 64
	MaxGridPageBytes   = 2 << 20
	MaxGridEdits       = 10000
)

// DataProvider is implemented by grid sessions. Query is read-only. Calls
// may run concurrently (two per view), never during a model or view mutation.
// Return a complete page with stable IDs and honor cancellation promptly.
type DataProvider interface {
	Query(context.Context, RangeRequest) (RangeResult, error)
}

// RangeRequest addresses a rectangle by zero-based positions in the view.
// Positions are never used to address edits.
type RangeRequest struct {
	SessionID   string `json:"sessionId"`
	ViewID      string `json:"viewId"`
	NodeID      string `json:"nodeId"`
	Revision    uint64 `json:"revision"`
	ViewVersion uint64 `json:"viewVersion"`
	Row         int    `json:"row"`
	Col         int    `json:"col"`
	Rows        int    `json:"rows"`
	Cols        int    `json:"cols"`
}

// RangeResult includes only the requested rows and columns, clipped to
// the dataset. Cells appear in Columns order, including blank cells.
type RangeResult struct {
	SessionID   string       `json:"sessionId"`
	ViewID      string       `json:"viewId"`
	NodeID      string       `json:"nodeId"`
	Revision    uint64       `json:"revision"`
	ViewVersion uint64       `json:"viewVersion"`
	TotalRows   int          `json:"totalRows"`
	TotalCols   int          `json:"totalCols"`
	Columns     []GridColumn `json:"columns"`
	Rows        []GridRow    `json:"rows"`
}

type GridColumn struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type GridRow struct {
	ID    string     `json:"id"`
	Cells []GridCell `json:"cells"`
}

// GridCell.Value is the exact value used for editing, including leading
// zeros and formula text. Display is only a presentation hint.
type GridCell struct {
	ColumnID string `json:"columnId"`
	Kind     string `json:"kind"`
	Value    string `json:"value"`
	Display  string `json:"display,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Tone     string `json:"tone,omitempty"`
	Tip      string `json:"tip,omitempty"`
}

type GridEdit struct {
	RowID    string `json:"rowId"`
	ColumnID string `json:"columnId"`
	Kind     string `json:"kind"`
	Value    string `json:"value"`
}

// GridEditPayload is one atomic operation. Providers must verify every
// stable ID and cell's writability before making any changes.
type GridEditPayload struct {
	Edits []GridEdit `json:"edits"`
}

type GridSort struct {
	ColumnID  string `json:"columnId"`
	Direction string `json:"direction"` // asc, desc, none
}

type GridFilter struct {
	Query string `json:"query"`
}

// GridStructure addresses an existing row or column. For insertions the
// ID is the anchor (optional for an empty axis), and position is before or after.
type GridStructure struct {
	RowID    string `json:"rowId,omitempty"`
	ColumnID string `json:"columnId,omitempty"`
	Position string `json:"position,omitempty"`
	Title    string `json:"title,omitempty"`
}
