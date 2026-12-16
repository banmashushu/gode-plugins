package xlsx

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// The sheet identity is carried in BOTH axes, even when two worksheets
// have identical shape and cell addresses.
type key struct {
	sheet *worksheet
	at    coord
}

type bookView struct {
	sheet   *worksheet
	version uint64
	mode    string
}
type delta struct {
	key           key
	before, after value
}
type action struct {
	id      string
	changes []delta
	size    int
}

var entryModes = []gp.Option{
	{ID: "auto", Title: "按原类型编辑"},
	{ID: "text", Title: "下一格 · 文本"},
	{ID: "number", Title: "下一格 · 数值"},
	{ID: "boolean", Title: "下一格 · 布尔值"},
	{ID: "formula", Title: "下一格 · 公式 (=)"},
}

func (b *book) state() gp.State {
	id := b.frontier
	if b.cursor > 0 {
		id = b.moves[b.cursor-1].id
	}
	return gp.State{Revision: b.revision, StateID: id, CanUndo: b.cursor > 0, CanRedo: b.cursor < len(b.moves)}
}
func (b *book) View(ctx context.Context, req gp.ViewRequest) (gp.ViewResult, error) {
	if req.SessionID != b.session || !gp.ValidSurfaceID(req.ViewID) {
		return gp.ViewResult{}, fail(gp.CodeExpired, "Unknown workbook")
	}
	if req.Revision != b.revision {
		return gp.ViewResult{}, fail(gp.CodeStale, "Stale workbook")
	}
	if err := ctx.Err(); err != nil {
		return gp.ViewResult{}, err
	}
	v := b.views[req.ViewID]
	if v == nil {
		v = &bookView{sheet: b.sheets[b.initial], version: 1, mode: "auto"}
		b.views[req.ViewID] = v
	}
	tabs := gp.Node{Type: "tabs", ID: "sheets", Props: gp.NodeProps{Label: "工作表", Selected: v.sheet.id}, Events: []string{"select"}}
	for _, s := range b.sheets {
		tabs.Props.Items = append(tabs.Props.Items, gp.Option{ID: s.id, Title: s.name})
	}
	root := &gp.Node{Type: "column", ID: "workbook", Props: gp.NodeProps{Gap: 4}, Children: []gp.Node{tabs}}
	grid := gp.Node{Type: "grid", ID: "cells", Props: gp.NodeProps{Label: v.sheet.name, Editable: b.reason == ""}}
	if b.reason != "" {
		root.Children = append(root.Children, gp.Node{Type: "text", ID: "notice", Props: gp.NodeProps{Text: "只读 · " + b.reason, Tone: "warning"}})
	} else {
		grid.Events = []string{"grid.edit"}
		mode := gp.Node{Type: "select", ID: "entry", Props: gp.NodeProps{Value: v.mode, Options: entryModes}, Events: []string{"change"}}
		msg := "空白单元格和普通粘贴按文本写入，公式在 Excel 中重算。"
		if v.mode != "auto" {
			msg = "仅对下一次单格写入生效，包括粘贴。"
		}
		if v.mode == "formula" {
			msg = "本次输入或粘贴将作为公式，须以 = 开头。"
		}
		help := gp.Node{Type: "text", ID: "hint", Props: gp.NodeProps{Text: msg, Tone: "muted", Grow: 2}}
		root.Children = append(root.Children, gp.Node{Type: "row", ID: "entry-bar", Props: gp.NodeProps{Gap: 10, Padding: 5}, Children: []gp.Node{mode, help}})
	}
	root.Children = append(root.Children, grid)
	return gp.ViewResult{Revision: b.revision, ViewVersion: v.version, Root: root}, nil
}

func (b *book) current(k key, c *cell) value {
	if changed, ok := b.edits[k]; ok {
		return changed
	}
	if c == nil {
		return value{kind: "blank"}
	}
	return c.original
}

func (b *book) cellValue(s *worksheet, at coord) gp.GridCell {
	c, style := s.lookup(at)
	v := b.current(key{s, at}, c)
	item := gp.GridCell{Kind: v.kind, Value: v.text, ReadOnly: b.reason != ""}
	if why := s.restriction(at); why != "" {
		item.ReadOnly, item.Tip, item.Tone = true, why, "muted"
	} else if c != nil && c.restriction != "" {
		item.ReadOnly, item.Tip, item.Tone = true, c.restriction, "muted"
	}
	formatted := v
	if v.kind == "formula" {
		if item.Tip == "" {
			item.Tip = v.text
		}
		// Never present a cached result as current after an edit. Reopening
		// before Excel recalculates is covered by calcCompleted="0".
		if c == nil || len(b.edits) != 0 || b.uncalculated {
			return item
		}
		formatted = c.cached
	}
	label := formatted.text
	switch formatted.kind {
	case "boolean":
		if truth(formatted.text) {
			label = "TRUE"
		} else {
			label = "FALSE"
		}
	case "number":
		label = numberLabel(formatted.text, b.formats[style])
	case "date":
		if !formatted.iso {
			label = dateLabel(formatted.text, classifyDate(b.formats[style]), b.date1904)
		}
	}
	if label != v.text {
		item.Display = label
	}
	return item
}

func (b *book) Query(ctx context.Context, req gp.RangeRequest) (gp.RangeResult, error) {
	if err := gp.ValidateRangeRequest(req); err != nil {
		return gp.RangeResult{}, err
	}
	v := b.views[req.ViewID]
	if req.SessionID != b.session || v == nil || req.NodeID != "cells" {
		return gp.RangeResult{}, fail(gp.CodeExpired, "Unknown workbook grid")
	}
	if req.Revision != b.revision || req.ViewVersion != v.version {
		return gp.RangeResult{}, fail(gp.CodeStale, "Stale sheet mapping")
	}
	s := v.sheet
	// A little space outside the used region lets the user fill new cells
	// without persisting phantom rows, columns or a dense rectangle.
	h, w := s.extent()
	rows := max(0, min(req.Rows, h-req.Row))
	cols := max(0, min(req.Cols, w-req.Col))
	p := gp.RangeResult{SessionID: b.session, ViewID: req.ViewID, NodeID: req.NodeID, Revision: b.revision, ViewVersion: v.version, TotalRows: h, TotalCols: w,
		Columns: make([]gp.GridColumn, cols), Rows: make([]gp.GridRow, rows)}
	for j := range p.Columns {
		n := req.Col + j + 1
		p.Columns[j] = gp.GridColumn{ID: s.id + ":c" + strconv.Itoa(n), Title: column(n)}
	}
	budget := gp.MaxGridPageBytes
	for i := range p.Rows {
		if err := ctx.Err(); err != nil {
			return gp.RangeResult{}, err
		}
		n := req.Row + i + 1
		row := gp.GridRow{ID: s.id + ":r" + strconv.Itoa(n), Cells: make([]gp.GridCell, cols)}
		for j, col := range p.Columns {
			item := b.cellValue(s, coord{n, req.Col + j + 1})
			item.ColumnID = col.ID
			budget -= len(item.Value) + len(item.Display) + len(item.Tip)
			if budget < 0 {
				return gp.RangeResult{}, limit("Worksheet page exceeds 2 MiB")
			}
			row.Cells[j] = item
		}
		p.Rows[i] = row
	}
	return p, ctx.Err()
}

func (s *worksheet) extent() (int, int) {
	return min(lastRow, max(100, s.used.row+20)), min(lastColumn, max(26, s.used.col+4))
}

func (b *book) Detach(_ context.Context, req gp.DetachRequest) error {
	delete(b.views, req.ViewID)
	return nil
}
func (b *book) Close(context.Context) error { return nil }

func (b *book) Event(ctx context.Context, req gp.EventRequest) (gp.EventResult, error) {
	v := b.views[req.ViewID]
	if req.SessionID != b.session || v == nil {
		return gp.EventResult{}, fail(gp.CodeExpired, "Unknown workbook view")
	}
	if req.BaseRevision != b.revision || req.ViewVersion != v.version {
		return gp.EventResult{}, fail(gp.CodeStale, "工作表或数据已变化，请刷新")
	}
	if err := ctx.Err(); err != nil {
		return gp.EventResult{}, err
	}
	result := func(refresh string) gp.EventResult {
		return gp.EventResult{State: b.state(), OpID: req.OpID, ViewVersion: v.version, Refresh: refresh}
	}
	if req.NodeID == "sheets" && req.Type == "select" {
		var arg struct{ ID string }
		if json.Unmarshal(req.Payload, &arg) == nil {
			for _, s := range b.sheets {
				if s.id == arg.ID {
					if v.sheet == s {
						return result("none"), nil
					}
					v.sheet, v.mode = s, "auto"
					v.version++
					return result("view"), nil
				}
			}
		}
		return gp.EventResult{}, invalid("Unknown worksheet")
	}
	if b.reason != "" {
		return gp.EventResult{}, fail(gp.CodeForbidden, "只读 · %s", b.reason)
	}
	if req.NodeID == "entry" && req.Type == "change" {
		var arg struct{ Value string }
		if json.Unmarshal(req.Payload, &arg) == nil {
			for _, opt := range entryModes {
				if opt.ID == arg.Value {
					v.mode = opt.ID
					v.version++
					return result("view"), nil
				}
			}
		}
		return gp.EventResult{}, invalid("Unknown entry mode")
	}
	var a action
	switch req.Type {
	case "undo":
		if b.cursor == 0 {
			return gp.EventResult{}, invalid("No action to undo")
		}
		a = b.moves[b.cursor-1]
	case "redo":
		if b.cursor == len(b.moves) {
			return gp.EventResult{}, invalid("No action to redo")
		}
		a = b.moves[b.cursor]
	case "grid.edit":
		if req.NodeID != "cells" {
			return gp.EventResult{}, invalid("Unknown grid")
		}
		var err error
		a, err = b.prepare(ctx, v, req.Payload)
		if err != nil {
			return gp.EventResult{}, err
		}
	default:
		return gp.EventResult{}, unsupported("Unsupported workbook event")
	}
	before := v.version
	if len(a.changes) > 0 {
		if err := b.commit(ctx, a, req.Type); err != nil {
			return gp.EventResult{}, err
		}
	}
	if v.mode != "auto" {
		v.mode = "auto"
		v.version++
	}
	if v.version != before {
		return result("view"), nil
	}
	if len(a.changes) == 0 {
		return result("none"), nil
	}
	return result("data"), nil
}

func axis(id, prefix string, max int) int {
	raw, ok := strings.CutPrefix(id, prefix)
	if !ok || raw == "" || raw[0] < '1' || raw[0] > '9' {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n > max {
		return 0
	}
	return n
}

func (b *book) prepare(ctx context.Context, v *bookView, payload []byte) (action, error) {
	var input gp.GridEditPayload
	if len(payload) > gp.MaxGridPageBytes {
		return action{}, limit("Paste exceeds 2 MiB")
	}
	if json.Unmarshal(payload, &input) != nil || len(input.Edits) == 0 {
		return action{}, invalid("Missing cell edits")
	}
	if len(input.Edits) > gp.MaxGridEdits {
		return action{}, limit("Too many cell edits")
	}
	if v.mode != "auto" && len(input.Edits) != 1 {
		return action{}, invalid("指定的录入类型仅支持一次修改一个单元格")
	}
	s := v.sheet
	rows, cols := s.extent()
	seen := make(map[coord]bool, len(input.Edits))
	var a action
	for i, e := range input.Edits {
		if err := ctx.Err(); err != nil {
			return action{}, err
		}
		at := coord{axis(e.RowID, s.id+":r", rows), axis(e.ColumnID, s.id+":c", cols)}
		if at.row == 0 || at.col == 0 || seen[at] {
			return action{}, invalid("第 %d 个编辑目标已失效或重复", i+1)
		}
		seen[at] = true
		c, style := s.lookup(at)
		if why := s.restriction(at); why != "" {
			return action{}, fail(gp.CodeForbidden, "%s · %s", at, why)
		}
		if c != nil && c.restriction != "" {
			return action{}, fail(gp.CodeForbidden, "%s · %s", at, c.restriction)
		}
		k := key{s, at}
		old := b.current(k, c)
		kind := e.Kind
		if kind != "blank" && v.mode != "auto" {
			kind = v.mode
		}
		next, err := b.parseInput(kind, e.Value, old, style)
		if err != nil {
			return action{}, invalid("%s · %s", at, err)
		}
		if next == old {
			continue
		}
		a.changes = append(a.changes, delta{k, old, next})
		a.size += len(old.text) + len(next.text) + 128
	}
	return a, nil
}

func (b *book) parseInput(kind, raw string, old value, style int) (value, error) {
	if !validText(raw) {
		return value{}, fmt.Errorf("文本不符合 Excel 字符要求")
	}
	if kind == "blank" && raw != "" {
		return value{}, fmt.Errorf("清空操作不能包含值")
	}
	if raw == "" {
		return value{kind: "blank"}, nil
	}
	v := value{kind: kind, text: raw}
	switch kind {
	case "text":
		if len(utf16.Encode([]rune(raw))) > 32767 {
			return value{}, fmt.Errorf("文本超过 32,767 个字符")
		}
	case "number":
		if !validNumber(raw) {
			return value{}, fmt.Errorf("请输入有效数值，或选择文本类型")
		}
		if classifyDate(b.formats[style]) != notDate {
			v.kind = "date"
		}
	case "boolean":
		switch strings.ToLower(raw) {
		case "true", "1":
			v.text = "1"
		case "false", "0":
			v.text = "0"
		default:
			return value{}, fmt.Errorf("请输入 TRUE、FALSE、1 或 0")
		}
	case "date":
		if old.iso {
			ok := false
			for _, layout := range []string{"2006-01-02", "2006-01-02T15:04:05", time.RFC3339} {
				if _, err := time.Parse(layout, raw); err == nil {
					ok = true
					break
				}
			}
			if !ok {
				return value{}, fmt.Errorf("请输入 ISO 日期或时间")
			}
			v.iso = true
		} else {
			typ := classifyDate(b.formats[style])
			if typ == notDate {
				return value{}, fmt.Errorf("单元格没有日期格式")
			}
			x, err := parseDate(raw, typ, b.date1904)
			if err != nil {
				return value{}, err
			}
			v.text = x
		}
	case "formula":
		if err := checkFormula(raw, b.sheetNames); err != nil {
			return value{}, err
		}
	default:
		return value{}, fmt.Errorf("不支持此单元格类型")
	}
	return v, nil
}

func validText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 32 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
			return false
		}
	}
	return true
}
