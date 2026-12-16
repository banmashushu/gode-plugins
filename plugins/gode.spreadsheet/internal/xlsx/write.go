package xlsx

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (b *book) apply(a action, forward bool) {
	for _, d := range a.changes {
		v := d.after
		if !forward {
			v = d.before
		}
		c, _ := d.key.sheet.lookup(d.key.at)
		if c != nil && v == c.original || c == nil && v.kind == "blank" {
			delete(b.edits, d.key)
		} else {
			b.edits[d.key] = v
		}
	}
}

// Stage the complete bounded output before acknowledging the operation.
// Even a failed compression, cancellation or invalid package leaves the
// prior save image and the document's undo/redo position intact.
func (b *book) commit(ctx context.Context, a action, op string) error {
	forward := op != "undo"
	b.apply(a, forward)
	out, err := b.rewrite(ctx)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		b.apply(a, !forward)
		return err
	}
	b.output = out
	switch op {
	case "undo":
		b.cursor--
	case "redo":
		b.cursor++
	default:
		a.id = "state" + strconv.FormatUint(b.revision+1, 10)
		clear(b.moves[b.cursor:])
		b.moves = append(b.moves[:b.cursor], a)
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
	s := a.changes[0].key.sheet
	rows, cols := s.extent()
	s.used = s.high
	for k, v := range b.edits {
		if k.sheet == s && v.kind != "blank" {
			_, s.used = include(coord{}, s.used, k.at)
		}
	}
	if h, w := s.extent(); h != rows || w != cols {
		for _, view := range b.views {
			if view.sheet == s {
				view.version++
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
	var r io.Reader = io.NewSectionReader(b.source, 0, b.source.Size())
	if len(b.edits) != 0 {
		if len(b.output) == 0 {
			return fail(gp.CodeLossy, "Missing workbook output")
		}
		r = bytes.NewReader(b.output)
	}
	_, err := io.Copy(out, contextReader{ctx, r})
	return err
}

type zipOutput struct {
	buf bytes.Buffer
	ctx context.Context
}

func (w *zipOutput) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > gp.MaxDocumentBytes-w.buf.Len() {
		return 0, limit("编辑后的工作簿超过 64 MiB")
	}
	return w.buf.Write(p)
}

type updates struct {
	source  []byte
	patches []replacement
}

func (u *updates) write(w io.Writer) error {
	offset := 0
	for _, edit := range u.patches {
		if edit.start < offset || edit.end < edit.start || edit.end > len(u.source) {
			return fail(gp.CodeLossy, "Overlapping workbook changes")
		}
		if _, err := w.Write(u.source[offset:edit.start]); err != nil {
			return err
		}
		if _, err := io.WriteString(w, edit.text); err != nil {
			return err
		}
		offset = edit.end
	}
	_, err := w.Write(u.source[offset:])
	return err
}

// Reuse original compressed records for every untouched part. In particular,
// hidden worksheets, drawings, row heights, styles and the full source range
// do not depend on what the grid happened to query.
func (b *book) rewrite(ctx context.Context) ([]byte, error) {
	if len(b.edits) == 0 {
		return nil, nil
	}
	// Count actual new nodes relative to the original archive. A snapshot
	// that exceeds the reader's limits would be impossible to reopen.
	cellCount, rowCount := b.cellCount, b.rowCount
	bySheet := make(map[*worksheet][]coord)
	shared, changedFormula := false, false
	for k, v := range b.edits {
		bySheet[k.sheet] = append(bySheet[k.sheet], k.at)
		c, _ := k.sheet.lookup(k.at)
		if c == nil {
			cellCount++
			if cellCount > maxCells {
				return nil, limit("保存后的单元格数将超过 1,000,000")
			}
		}
		if c != nil && c.shared {
			shared = true
		}
		if v.kind == "formula" || c != nil && c.original.kind == "formula" {
			changedFormula = true
		}
	}
	parts := make(map[string]updates)
	for s, addresses := range bySheet {
		u, err := b.sheetEdits(ctx, s, addresses, &rowCount)
		if err != nil {
			return nil, err
		}
		parts[s.part] = u
	}
	if shared {
		// New strings are inline. Retain all original string indices and
		// rich runs. Optional counts no longer describe the references.
		tag := b.sharedTag
		head := tag.opening(b.sharedXML)
		next := patchAttr(patchAttr(head, "count", nil), "uniqueCount", nil)
		if next != head {
			parts[b.sharedName] = updates{b.sharedXML, []replacement{{tag.start, tag.head, next}}}
		}
	}
	if b.formulas || changedFormula {
		parts[b.mainName] = b.recalculate()
	}
	remove := ""
	if changedFormula && b.chain != "" {
		// A formula added or removed may invalidate the optional order of
		// calculation. Delete only that derived part and its two references.
		remove = b.chain
		if err := b.unlinkChain(ctx, parts); err != nil {
			return nil, err
		}
	}
	sink := &zipOutput{ctx: ctx}
	out := zip.NewWriter(sink)
	if err := out.SetComment(b.zip.Comment); err != nil {
		return nil, err
	}
	var total int64
	for _, file := range b.zip.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if file.Name == remove {
			continue
		}
		u, changed := parts[file.Name]
		if !changed {
			total += int64(file.UncompressedSize64)
			if err := out.Copy(file); err != nil {
				return nil, err
			}
			continue
		}
		size := int64(len(u.source))
		for _, edit := range u.patches {
			size += int64(len(edit.text)) - int64(edit.end-edit.start)
		}
		if size > maxXML {
			return nil, limit("Edited worksheet exceeds the XML limit")
		}
		total += size
		header := file.FileHeader
		header.Modified = time.Time{} // existing extended timestamps are already in Extra
		w, err := out.CreateHeader(&header)
		if err != nil {
			return nil, err
		}
		if err = u.write(w); err != nil {
			return nil, err
		}
	}
	if total > maxExpanded {
		return nil, limit("Expanded workbook exceeds the size limit")
	}
	if err := out.Close(); err != nil {
		return nil, err
	}
	return sink.buf.Bytes(), nil
}

func (b *book) recalculate() updates {
	r := replacement{b.calcAt, b.calcAt, "<" + b.mainPrefix + `calcPr calcId="0" fullCalcOnLoad="1" forceFullCalc="1" calcCompleted="0"/>`}
	if b.calc.head != 0 {
		tag := b.calc.opening(b.main)
		tag = setAttr(tag, "calcId", "0")
		tag = setAttr(tag, "fullCalcOnLoad", "1")
		tag = setAttr(tag, "forceFullCalc", "1")
		tag = setAttr(tag, "calcCompleted", "0")
		r = replacement{b.calc.start, b.calc.head, tag}
	}
	return updates{b.main, []replacement{r}}
}

func (b *book) unlinkChain(ctx context.Context, parts map[string]updates) error {
	for _, part := range []string{b.mainRels, "[Content_Types].xml"} {
		data, err := b.read(ctx, part)
		if err != nil {
			return err
		}
		root, ns := "Relationships", relsNS
		if part == "[Content_Types].xml" {
			root, ns = "Types", contentNS
		}
		var found bool
		var removals []replacement
		err = walk(ctx, data, root, ns, func(p xmlPath, t xml.Token) error {
			if len(p) != 2 {
				return nil
			}
			switch n := t.(type) {
			case xml.StartElement:
				found = p.is("Types", "Override") && attr(n, "PartName") == "/"+b.chain ||
					p.is("Relationships", "Relationship") && (attr(n, "Type") == officeNS+"/calcChain" || attr(n, "Type") == strictOfficeNS+"/calcChain")
			case xml.EndElement:
				if found {
					removals = append(removals, replacement{p[1].start, p[1].end, ""})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(removals) != 1 {
			return fail(gp.CodeLossy, "无法安全更新工作簿的公式计算链")
		}
		parts[part] = updates{data, removals}
	}
	return nil
}

func (b *book) sheetEdits(ctx context.Context, s *worksheet, points []coord, rowCount *int) (updates, error) {
	u := updates{source: s.raw}
	slices.SortFunc(points, func(a, b coord) int {
		if a.row != b.row {
			return cmp.Compare(a.row, b.row)
		}
		return cmp.Compare(a.col, b.col)
	})
	lo, hi := s.low, s.high
	for i := 0; i < len(points); {
		if err := ctx.Err(); err != nil {
			return updates{}, err
		}
		n := points[i].row
		j := i
		for j < len(points) && points[j].row == n {
			lo, hi = include(lo, hi, points[j])
			j++
		}
		idx, found := s.rowIndex(n)
		if !found {
			*rowCount++
			if *rowCount > maxRowsIndexed {
				return updates{}, limit("保存后的行记录数将超过 1,048,576")
			}
			pos := s.data.tail
			if idx < len(s.rows) {
				pos = s.rows[idx].xml.start
			}
			prefix := s.data.prefix(s.raw)
			tag := `<` + prefix + `row r="` + strconv.Itoa(n) + `">`
			u.patches = append(u.patches, replacement{pos, pos, tag + b.newFields(s, points[i:j], prefix) + "</" + prefix + "row>"})
		} else {
			row := &s.rows[idx]
			tag := row.xml
			prefix := tag.prefix(s.raw)
			if tag.empty(s.raw) {
				start := patchAttr(tag.opening(s.raw), "spans", nil)
				start = strings.TrimSuffix(start, "/>") + ">"
				u.patches = append(u.patches, replacement{tag.start, tag.end, start + b.newFields(s, points[i:j], prefix) + "</" + prefix + "row>"})
			} else {
				inserted := false
				for _, at := range points[i:j] {
					k := sort.Search(len(row.cells), func(k int) bool { return row.cells[k].at.col >= at.col })
					v := b.edits[key{s, at}]
					if k < len(row.cells) && row.cells[k].at == at {
						old := row.cells[k].xml
						u.patches = append(u.patches, replacement{old.start, old.end, renderCell(old.opening(s.raw), old.prefix(s.raw), v)})
					} else {
						inserted = true
						pos := tag.head
						if k > 0 {
							pos = row.cells[k-1].xml.end
						}
						u.patches = append(u.patches, replacement{pos, pos, newField(prefix, at, v)})
					}
				}
				if inserted {
					start := tag.opening(s.raw)
					if updated := patchAttr(start, "spans", nil); updated != start {
						u.patches = append(u.patches, replacement{tag.start, tag.head, updated})
					}
				}
			}
		}
		i = j
	}
	if s.data.empty(s.raw) {
		// All the new rows share one insertion point inside <sheetData/>.
		start := strings.TrimSuffix(s.data.opening(s.raw), "/>") + ">"
		var body strings.Builder
		body.WriteString(start)
		for _, r := range u.patches {
			body.WriteString(r.text)
		}
		body.WriteString("</" + s.data.prefix(s.raw) + "sheetData>")
		u.patches = []replacement{{s.data.start, s.data.end, body.String()}}
	}
	if s.dimension.head != 0 {
		ref := lo.String()
		if hi != lo {
			ref += ":" + hi.String()
		}
		tag := s.dimension
		head := tag.opening(s.raw)
		if changed := setAttr(head, "ref", ref); changed != head {
			u.patches = append(u.patches, replacement{tag.start, tag.head, changed})
		}
	}
	slices.SortStableFunc(u.patches, func(a, b replacement) int {
		if a.start != b.start {
			return cmp.Compare(a.start, b.start)
		}
		return cmp.Compare(a.end, b.end)
	})
	return u, nil
}

func (b *book) newFields(s *worksheet, points []coord, prefix string) string {
	var result strings.Builder
	for _, at := range points {
		result.WriteString(newField(prefix, at, b.edits[key{s, at}]))
	}
	return result.String()
}

func newField(prefix string, at coord, v value) string {
	return renderCell("<"+prefix+`c r="`+at.String()+`">`, prefix, v)
}

func renderCell(start, prefix string, v value) string {
	start = strings.TrimSuffix(start, "/>")
	start = strings.TrimSuffix(start, ">") + ">"
	kind := ""
	var inner string
	wrap := func(name, s string) string { return "<" + prefix + name + ">" + s + "</" + prefix + name + ">" }
	switch v.kind {
	case "text":
		kind = "inlineStr"
		inner = wrap("is", "<"+prefix+`t xml:space="preserve">`+encodeText(v.text)+"</"+prefix+"t>")
	case "formula":
		inner = wrap("f", escape(strings.TrimPrefix(v.text, "=")))
	case "number", "boolean", "date":
		if v.kind == "boolean" {
			kind = "b"
		} else if v.iso {
			kind = "d"
		}
		inner = wrap("v", escape(v.text))
	}
	if kind == "" {
		start = patchAttr(start, "t", nil)
	} else {
		start = setAttr(start, "t", kind)
	}
	if inner == "" {
		return strings.TrimSuffix(start, ">") + "/>"
	}
	return start + inner + "</" + prefix + "c>"
}
