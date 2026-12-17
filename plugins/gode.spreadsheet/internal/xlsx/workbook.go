package xlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
	"github.com/xuri/excelize/v2"
)

type Provider struct{}

type worksheet struct {
	id     string
	name   string
	high   coord // original used bottom-right
	used   coord // current used bottom-right
	merges []cellRange
	locked []lockedRange
}

func (s *worksheet) extent() (int, int) {
	return min(lastRow, max(100, s.used.row+20)), min(lastColumn, max(26, s.used.col+4))
}

func (s *worksheet) restriction(at coord) string {
	for _, m := range s.merges {
		if m.contains(at) && at != m.top {
			return "合并区域非左上角单元格不可编辑"
		}
	}
	for _, l := range s.locked {
		if l.area.contains(at) {
			return l.reason
		}
	}
	return ""
}

type cellKey struct {
	sheet *worksheet
	at    coord
}

// cellVal represents an immutable logical cell snapshot for editing and undo/redo.
type cellVal struct {
	kind string // "blank", "text", "number", "boolean", "date", "formula", "error"
	text string // raw string / formula (with leading =) / numeric literal / "1" or "0"
}

type bookView struct {
	sheet   *worksheet
	version uint64
	mode    string
}

type delta struct {
	key           cellKey
	before, after cellVal
}

type action struct {
	id      string
	changes []delta
	size    int
}

type book struct {
	file       *excelize.File
	original   []byte
	session    string
	reason     string
	date1904   bool
	sheets     []*worksheet
	sheetNames map[string]bool
	initial    int
	views      map[string]*bookView
	edits      map[cellKey]cellVal
	origCells  map[cellKey]cellVal
	output     []byte
	revision   uint64
	moves      []action
	cursor     int
	frontier   string
}

var entryModes = []gp.Option{
	{ID: "auto", Title: "按原类型编辑"},
	{ID: "text", Title: "下一格 · 文本"},
	{ID: "number", Title: "下一格 · 数值"},
	{ID: "boolean", Title: "下一格 · 布尔值"},
	{ID: "formula", Title: "下一格 · 公式 (=)"},
}

func (Provider) Open(ctx context.Context, req gp.OpenRequest, src gp.Snapshot) (gp.Session, gp.State, error) {
	if err := ctx.Err(); err != nil {
		return nil, gp.State{}, err
	}
	if req.Source == nil || req.Source.Kind != "bytes" || !strings.EqualFold(path.Ext(req.Source.Name), ".xlsx") || src == nil || req.Mode != "edit" && req.Mode != "read" {
		return nil, gp.State{}, unsupported("Expected an XLSX byte snapshot")
	}
	if src.Size() < 0 || src.Size() > gp.MaxDocumentBytes {
		return nil, gp.State{}, limit("XLSX file exceeds 64 MiB")
	}
	raw := make([]byte, src.Size())
	if _, err := io.ReadFull(io.NewSectionReader(src, 0, src.Size()), raw); err != nil {
		return nil, gp.State{}, unsupported("无法读取 XLSX 文件内容")
	}
	b := &book{
		original:   raw,
		session:    req.SessionID,
		frontier:   "original",
		sheetNames: make(map[string]bool),
		views:      make(map[string]*bookView),
		edits:      make(map[cellKey]cellVal),
		origCells:  make(map[cellKey]cellVal),
	}
	if req.Mode == "read" {
		b.reason = "文件以只读方式打开"
	}
	if err := b.inspectArchive(ctx, raw); err != nil {
		return nil, gp.State{}, err
	}
	if err := b.openExcelize(ctx, raw); err != nil {
		return nil, gp.State{}, err
	}
	return b, b.state(), nil
}

func (b *book) restrict(why string) {
	if b.reason == "" {
		b.reason = why
	}
}

// inspectArchive performs fast ZIP-level safety checks before passing untrusted
// bytes to excelize (zip bombs, encrypted zips, macros, signatures, protections).
func (b *book) inspectArchive(ctx context.Context, raw []byte) error {
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return unsupported("无法打开加密、损坏或非 XLSX 文件")
	}
	if len(z.File) > maxParts {
		return limit("Too many XLSX package parts")
	}
	var total uint64
	for _, f := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(f.Name, "/")
		lower := strings.ToLower(name)
		if !utf8.ValidString(name) || name == "" || strings.Contains(name, "\x00") {
			return unsupported("Invalid XLSX part name")
		}
		if f.Flags&1 != 0 {
			return unsupported("不支持加密工作簿")
		}
		if f.UncompressedSize64 > maxExpanded-total {
			return limit("Expanded XLSX exceeds 256 MiB")
		}
		total += f.UncompressedSize64
		switch {
		case strings.Contains(lower, "vbaproject"), strings.Contains(lower, "/macrosheets/"), strings.Contains(lower, "activex/"):
			return unsupported("不支持宏或活动控件工作簿")
		case strings.HasPrefix(lower, "_xmlsignatures/"):
			b.restrict("工作簿具有数字签名")
		case strings.HasPrefix(lower, "xl/externallinks/"), lower == "xl/connections.xml", strings.HasPrefix(lower, "xl/querytables/"):
			b.restrict("工作簿含外部数据或连接")
		case strings.HasPrefix(lower, "xl/pivottables/"), strings.HasPrefix(lower, "xl/pivotcache/"), strings.HasPrefix(lower, "xl/slicers/"):
			b.restrict("工作簿含数据透视表或切片器")
		}
		if lower == "xl/workbook.xml" || (strings.HasPrefix(lower, "xl/worksheets/") && strings.HasSuffix(lower, ".xml")) {
			if f.UncompressedSize64 <= maxXML {
				rc, openErr := f.Open()
				if openErr == nil {
					snippet, _ := io.ReadAll(io.LimitReader(rc, int64(f.UncompressedSize64)))
					_ = rc.Close()
					if hasActiveProtection(snippet, "workbookProtection") {
						b.restrict("工作簿已启用保护")
					} else if hasActiveProtection(snippet, "sheetProtection") {
						b.restrict("工作表已启用保护")
					}
				}
			}
		}
	}
	return nil
}

// hasActiveProtection returns true when an OOXML protection element actually
// enables any lock/password attribute (ignoring empty <workbookProtection/>).
func hasActiveProtection(raw []byte, elemName string) bool {
	if !bytes.Contains(raw, []byte(elemName)) {
		return false
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != elemName {
			continue
		}
		for _, a := range se.Attr {
			v := strings.TrimSpace(strings.ToLower(a.Value))
			if v != "" && v != "0" && v != "false" {
				return true
			}
		}
	}
}

func (b *book) openExcelize(ctx context.Context, raw []byte) error {
	f, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{
		UnzipSizeLimit:    maxExpanded,
		UnzipXMLSizeLimit: maxXML,
	})
	if err != nil {
		return unsupported("无法解析 XLSX 工作簿：%v", err)
	}
	b.file = f

	if props, err := f.GetWorkbookProps(); err == nil && props.Date1904 != nil {
		b.date1904 = *props.Date1904
	}

	sheetList := f.GetSheetList()
	if len(sheetList) == 0 {
		_ = f.Close()
		b.file = nil
		return unsupported("工作簿不包含任何工作表")
	}
	if len(sheetList) > maxSheets {
		_ = f.Close()
		b.file = nil
		return limit("工作表数量超过 256 上限")
	}

	activeIdx := f.GetActiveSheetIndex()
	for idx, name := range sheetList {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			b.file = nil
			return err
		}
		b.sheetNames[strings.ToLower(name)] = true
		visible, err := f.GetSheetVisible(name)
		if err != nil || !visible {
			continue
		}
		ws := &worksheet{
			id:   fmt.Sprintf("s%d", idx+1),
			name: name,
		}
		if dim, err := f.GetSheetDimension(name); err == nil && dim != "" {
			if r, ok := parseRange(dim); ok {
				ws.high = r.bottom
				ws.used = r.bottom
			}
		}
		// Fallback extent scan if dimension tag is missing or undersized.
		if ws.high.row == 0 || ws.high.col == 0 {
			if rows, err := f.Rows(name); err == nil {
				rowNum := 0
				for rows.Next() {
					rowNum++
					if cols, err := rows.Columns(excelize.Options{RawCellValue: true}); err == nil {
						if len(cols) > 0 {
							if rowNum > ws.high.row {
								ws.high.row = rowNum
							}
							if len(cols) > ws.high.col {
								ws.high.col = len(cols)
							}
						}
					}
				}
				_ = rows.Close()
				ws.used = ws.high
			}
		}
		if merges, err := f.GetMergeCells(name); err == nil {
			for _, m := range merges {
				if r, ok := parseRange(m.GetStartAxis() + ":" + m.GetEndAxis()); ok {
					ws.merges = append(ws.merges, r)
				}
			}
		}
		if tables, err := f.GetTables(name); err == nil {
			for _, tbl := range tables {
				if r, ok := parseRange(tbl.Range); ok {
					// Protect header row of structured Excel tables when enabled.
					if tbl.ShowHeaderRow == nil || *tbl.ShowHeaderRow {
						ws.locked = append(ws.locked, lockedRange{
							area:   cellRange{top: r.top, bottom: coord{row: r.top.row, col: r.bottom.col}},
							reason: "Excel 结构化表格表头不可直接修改",
						})
					}
				}
			}
		}
		if idx == activeIdx {
			b.initial = len(b.sheets)
		}
		b.sheets = append(b.sheets, ws)
	}
	if len(b.sheets) == 0 {
		_ = f.Close()
		b.file = nil
		return unsupported("工作簿没有可见的工作表")
	}
	return nil
}

func (b *book) state() gp.State {
	id := b.frontier
	if b.cursor > 0 {
		id = b.moves[b.cursor-1].id
	}
	return gp.State{
		Revision: b.revision,
		StateID:  id,
		CanUndo:  b.cursor > 0,
		CanRedo:  b.cursor < len(b.moves),
	}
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
		msg := "空白单元格和普通粘贴按文本写入，公式由 excelize 实时计算并同步回写。"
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

// readLogicalCell inspects the current logical value of (s, at) from excelize.
func (b *book) readLogicalCell(s *worksheet, at coord) (cellVal, string, string) {
	axis, err := excelize.CoordinatesToCellName(at.col, at.row)
	if err != nil {
		return cellVal{kind: "blank"}, "", ""
	}
	formula, _ := b.file.GetCellFormula(s.name, axis)
	if formula != "" {
		rawFormula := formula
		if !strings.HasPrefix(rawFormula, "=") {
			rawFormula = "=" + rawFormula
		}
		display := ""
		if len(b.edits) == 0 {
			// Use cached formatted value before any edits if present.
			if cached, err := b.file.GetCellValue(s.name, axis); err == nil && cached != "" {
				display = cached
			}
		}
		if display == "" {
			if calc, err := b.file.CalcCellValue(s.name, axis); err == nil {
				display = calc
			}
		}
		return cellVal{kind: "formula", text: rawFormula}, display, ""
	}

	ct, _ := b.file.GetCellType(s.name, axis)
	raw, _ := b.file.GetCellValue(s.name, axis, excelize.Options{RawCellValue: true})
	display, _ := b.file.GetCellValue(s.name, axis)

	switch ct {
	case excelize.CellTypeUnset:
		if raw == "" {
			return cellVal{kind: "blank"}, "", ""
		}
		if isDateStyle(b.file, s.name, axis) {
			return cellVal{kind: "date", text: raw}, display, ""
		}
		if validNumber(raw) {
			return cellVal{kind: "number", text: raw}, display, ""
		}
		return cellVal{kind: "text", text: raw}, display, ""
	case excelize.CellTypeBool:
		val := "0"
		disp := "FALSE"
		if strings.EqualFold(raw, "true") || raw == "1" {
			val = "1"
			disp = "TRUE"
		}
		return cellVal{kind: "boolean", text: val}, disp, ""
	case excelize.CellTypeDate:
		return cellVal{kind: "date", text: raw}, display, ""
	case excelize.CellTypeNumber:
		if isDateStyle(b.file, s.name, axis) {
			return cellVal{kind: "date", text: raw}, display, ""
		}
		return cellVal{kind: "number", text: raw}, display, ""
	case excelize.CellTypeError:
		return cellVal{kind: "error", text: raw}, display, ""
	case excelize.CellTypeFormula:
		return cellVal{kind: "formula", text: raw}, display, ""
	default:
		// SharedString or InlineString
		restriction := ""
		if runs, err := b.file.GetCellRichText(s.name, axis); err == nil && len(runs) > 1 {
			restriction = "富文本单元格只读，避免丢失局部样式"
		}
		return cellVal{kind: "text", text: raw}, raw, restriction
	}
}

func (b *book) cellValue(s *worksheet, at coord) gp.GridCell {
	val, display, cellRestrict := b.readLogicalCell(s, at)
	item := gp.GridCell{
		Kind:     val.kind,
		Value:    val.text,
		ReadOnly: b.reason != "",
	}
	if why := s.restriction(at); why != "" {
		item.ReadOnly, item.Tip, item.Tone = true, why, "muted"
	} else if cellRestrict != "" {
		item.ReadOnly, item.Tip, item.Tone = true, cellRestrict, "muted"
	}
	if val.kind == "formula" && item.Tip == "" {
		item.Tip = val.text
	}
	if display != "" && display != val.text {
		item.Display = display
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
	h, w := s.extent()
	rows := max(0, min(req.Rows, h-req.Row))
	cols := max(0, min(req.Cols, w-req.Col))
	p := gp.RangeResult{
		SessionID:   b.session,
		ViewID:      req.ViewID,
		NodeID:      req.NodeID,
		Revision:    b.revision,
		ViewVersion: v.version,
		TotalRows:   h,
		TotalCols:   w,
		Columns:     make([]gp.GridColumn, cols),
		Rows:        make([]gp.GridRow, rows),
	}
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

func (b *book) Detach(_ context.Context, req gp.DetachRequest) error {
	delete(b.views, req.ViewID)
	return nil
}

func (b *book) Close(context.Context) error {
	if b.file != nil {
		err := b.file.Close()
		b.file = nil
		return err
	}
	return nil
}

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
	var act action
	switch req.Type {
	case "undo":
		if b.cursor == 0 {
			return gp.EventResult{}, invalid("No action to undo")
		}
		act = b.moves[b.cursor-1]
	case "redo":
		if b.cursor == len(b.moves) {
			return gp.EventResult{}, invalid("No action to redo")
		}
		act = b.moves[b.cursor]
	case "grid.edit":
		if req.NodeID != "cells" {
			return gp.EventResult{}, invalid("Unknown grid")
		}
		var err error
		act, err = b.prepare(ctx, v, req.Payload)
		if err != nil {
			return gp.EventResult{}, err
		}
	default:
		return gp.EventResult{}, unsupported("Unsupported workbook event")
	}
	before := v.version
	if len(act.changes) > 0 {
		if err := b.commit(ctx, act, req.Type); err != nil {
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
	if len(act.changes) == 0 {
		return result("none"), nil
	}
	return result("data"), nil
}

func axisNum(id, prefix string, maxVal int) int {
	raw, ok := strings.CutPrefix(id, prefix)
	if !ok || raw == "" || raw[0] < '1' || raw[0] > '9' {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n > maxVal {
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
	var act action
	for i, e := range input.Edits {
		if err := ctx.Err(); err != nil {
			return action{}, err
		}
		at := coord{axisNum(e.RowID, s.id+":r", rows), axisNum(e.ColumnID, s.id+":c", cols)}
		if at.row == 0 || at.col == 0 || seen[at] {
			return action{}, invalid("第 %d 个编辑目标已失效或重复", i+1)
		}
		seen[at] = true
		if why := s.restriction(at); why != "" {
			return action{}, fail(gp.CodeForbidden, "%s · %s", at, why)
		}
		old, _, cellRestrict := b.readLogicalCell(s, at)
		if cellRestrict != "" {
			return action{}, fail(gp.CodeForbidden, "%s · %s", at, cellRestrict)
		}
		kind := e.Kind
		if kind != "blank" && v.mode != "auto" {
			kind = v.mode
		}
		next, err := b.parseInput(s, at, kind, e.Value)
		if err != nil {
			return action{}, invalid("%s · %s", at, err)
		}
		if next == old {
			continue
		}
		act.changes = append(act.changes, delta{key: cellKey{s, at}, before: old, after: next})
		act.size += len(old.text) + len(next.text) + 128
	}
	return act, nil
}

func (b *book) parseInput(s *worksheet, at coord, kind, raw string) (cellVal, error) {
	if !validText(raw) {
		return cellVal{}, fmt.Errorf("文本不符合 Excel 字符要求")
	}
	if kind == "blank" && raw != "" {
		return cellVal{}, fmt.Errorf("清空操作不能包含值")
	}
	if raw == "" {
		return cellVal{kind: "blank"}, nil
	}
	switch kind {
	case "text":
		if len(utf16.Encode([]rune(raw))) > 32767 {
			return cellVal{}, fmt.Errorf("文本超过 32,767 个字符")
		}
		return cellVal{kind: "text", text: raw}, nil
	case "number":
		if !validNumber(raw) {
			return cellVal{}, fmt.Errorf("请输入有效数值，或选择文本类型")
		}
		axis, _ := excelize.CoordinatesToCellName(at.col, at.row)
		if isDateStyle(b.file, s.name, axis) {
			return cellVal{kind: "date", text: raw}, nil
		}
		return cellVal{kind: "number", text: raw}, nil
	case "boolean":
		switch strings.ToLower(raw) {
		case "true", "1":
			return cellVal{kind: "boolean", text: "1"}, nil
		case "false", "0":
			return cellVal{kind: "boolean", text: "0"}, nil
		default:
			return cellVal{}, fmt.Errorf("请输入 TRUE、FALSE、1 或 0")
		}
	case "date":
		serial, err := parseDateInput(raw, b.date1904)
		if err != nil {
			return cellVal{}, err
		}
		return cellVal{kind: "date", text: strconv.FormatFloat(serial, 'f', -1, 64)}, nil
	case "formula":
		if err := checkFormula(raw, b.sheetNames); err != nil {
			return cellVal{}, err
		}
		return cellVal{kind: "formula", text: raw}, nil
	default:
		return cellVal{}, fmt.Errorf("不支持的单元格类型 %q", kind)
	}
}

func (b *book) applyCellToExcelize(s *worksheet, at coord, v cellVal) error {
	axis, err := excelize.CoordinatesToCellName(at.col, at.row)
	if err != nil {
		return err
	}
	switch v.kind {
	case "blank":
		return b.file.SetCellValue(s.name, axis, nil)
	case "text":
		return b.file.SetCellStr(s.name, axis, v.text)
	case "number", "date":
		if i, err := strconv.ParseInt(v.text, 10, 64); err == nil && strconv.FormatInt(i, 10) == v.text {
			return b.file.SetCellInt(s.name, axis, i)
		}
		n, err := strconv.ParseFloat(v.text, 64)
		if err != nil {
			return err
		}
		return b.file.SetCellFloat(s.name, axis, n, -1, 64)
	case "boolean":
		return b.file.SetCellBool(s.name, axis, v.text == "1")
	case "formula":
		return b.file.SetCellFormula(s.name, axis, v.text)
	default:
		return b.file.SetCellStr(s.name, axis, v.text)
	}
}

func (b *book) applyAction(act action, forward bool) error {
	for idx, d := range act.changes {
		if _, tracked := b.origCells[d.key]; !tracked {
			b.origCells[d.key] = d.before
		}
		target := d.after
		if !forward {
			target = d.before
		}
		if err := b.applyCellToExcelize(d.key.sheet, d.key.at, target); err != nil {
			// Roll back already applied deltas in this batch.
			for j := idx - 1; j >= 0; j-- {
				prev := act.changes[j]
				revert := prev.before
				if !forward {
					revert = prev.after
				}
				_ = b.applyCellToExcelize(prev.key.sheet, prev.key.at, revert)
			}
			return err
		}
		if orig := b.origCells[d.key]; target == orig {
			delete(b.edits, d.key)
		} else {
			b.edits[d.key] = target
		}
	}
	return nil
}

type boundedBuf struct {
	buf bytes.Buffer
	ctx context.Context
}

func (w *boundedBuf) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > gp.MaxDocumentBytes-w.buf.Len() {
		return 0, limit("编辑后的工作簿超过 64 MiB")
	}
	return w.buf.Write(p)
}

func (b *book) stageOutput(ctx context.Context) ([]byte, error) {
	if len(b.edits) == 0 {
		return nil, nil
	}
	if err := b.file.UpdateLinkedValue(); err != nil {
		return nil, err
	}
	fullCalc := true
	forceCalc := true
	calcDone := false
	_ = b.file.SetCalcProps(&excelize.CalcPropsOptions{
		FullCalcOnLoad: &fullCalc,
		ForceFullCalc:  &forceCalc,
		CalcCompleted:  &calcDone,
	})
	sink := &boundedBuf{ctx: ctx}
	if _, err := b.file.WriteTo(sink); err != nil {
		return nil, err
	}
	return sink.buf.Bytes(), nil
}

func (b *book) commit(ctx context.Context, act action, op string) error {
	forward := op != "undo"
	if err := b.applyAction(act, forward); err != nil {
		return err
	}
	out, err := b.stageOutput(ctx)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = b.applyAction(act, !forward)
		return err
	}
	b.output = out
	switch op {
	case "undo":
		b.cursor--
	case "redo":
		b.cursor++
	default:
		act.id = "state" + strconv.FormatUint(b.revision+1, 10)
		clear(b.moves[b.cursor:])
		b.moves = append(b.moves[:b.cursor], act)
		size := 0
		for i := len(b.moves) - 1; i >= 0; i-- {
			size += b.moves[i].size
			if len(b.moves)-i > 256 || size > 8<<20 && i < len(b.moves)-1 {
				b.frontier = b.moves[i].id
				clear(b.moves[:i+1])
				b.moves = b.moves[i+1:]
				break
			}
		}
		b.cursor = len(b.moves)
	}
	b.revision++
	touched := make(map[*worksheet]bool)
	for _, d := range act.changes {
		touched[d.key.sheet] = true
	}
	for s := range touched {
		rows, cols := s.extent()
		s.used = s.high
		for k, v := range b.edits {
			if k.sheet == s && v.kind != "blank" {
				if k.at.row > s.used.row {
					s.used.row = k.at.row
				}
				if k.at.col > s.used.col {
					s.used.col = k.at.col
				}
			}
		}
		if h, w := s.extent(); h != rows || w != cols {
			for _, view := range b.views {
				if view.sheet == s {
					view.version++
				}
			}
		}
	}
	return nil
}

func (b *book) Serialize(ctx context.Context, revision uint64, out io.Writer) error {
	if b.reason != "" {
		return fail(gp.CodeForbidden, "只读 · %s", b.reason)
	}
	if b.revision != revision {
		return fail(gp.CodeStale, "Stale workbook save")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data := b.original
	if len(b.edits) != 0 {
		if len(b.output) == 0 {
			return fail(gp.CodeLossy, "Missing workbook output")
		}
		data = b.output
	}
	_, err := io.Copy(out, bytes.NewReader(data))
	return err
}
