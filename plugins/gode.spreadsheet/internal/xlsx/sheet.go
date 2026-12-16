package xlsx

import (
	"context"
	"encoding/xml"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	lastRow    = 1048576
	lastColumn = 16384
)

type coord struct{ row, col int } // one-based absolute worksheet coordinates
type value struct {
	kind, text string
	iso        bool
}
type cell struct {
	at               coord
	xml              span
	style            int
	original, cached value
	shared           bool
	restriction      string
}
type row struct {
	num   int
	xml   span
	cells []cell
	style int
}
type region struct {
	first, last coord
	merge       bool
	reason      string
	maxEnd      int
}
type worksheet struct {
	id, name, part  string
	raw             []byte
	dimension, data span
	low, high, used coord
	rows            []row
	regions         []region
	colStyles       map[int]int
	tableIDs        []string
}

func column(n int) string {
	var buf [3]byte
	i := len(buf)
	for n > 0 {
		n--
		i--
		buf[i] = byte('A' + n%26)
		n /= 26
	}
	return string(buf[i:])
}
func (a coord) String() string { return column(a.col) + strconv.Itoa(a.row) }

func parseCoord(s string) (coord, bool) {
	s = strings.TrimPrefix(s, "$")
	i, col := 0, 0
	for i < len(s) && i < 3 {
		c := s[i]
		if 'a' <= c && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c < 'A' || c > 'Z' {
			break
		}
		col = col*26 + int(c-'A') + 1
		i++
	}
	s = strings.TrimPrefix(s[i:], "$")
	if col == 0 || col > lastColumn || s == "" || s[0] < '1' || s[0] > '9' {
		return coord{}, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n > lastRow {
		return coord{}, false
	}
	return coord{n, col}, true
}
func parseBounds(s string) (coord, coord, bool) {
	first, last, pair := strings.Cut(s, ":")
	lo, ok := parseCoord(first)
	if !pair {
		return lo, lo, ok
	}
	hi, good := parseCoord(last)
	return lo, hi, ok && good && lo.row <= hi.row && lo.col <= hi.col
}
func include(lo, hi coord, at coord) (coord, coord) {
	if lo.row == 0 || at.row < lo.row {
		lo.row = at.row
	}
	if lo.col == 0 || at.col < lo.col {
		lo.col = at.col
	}
	hi.row = max(hi.row, at.row)
	hi.col = max(hi.col, at.col)
	return lo, hi
}

func (s *worksheet) extend(at coord) { s.low, s.high = include(s.low, s.high, at) }

func (s *worksheet) rowIndex(n int) (int, bool) {
	r := sort.Search(len(s.rows), func(i int) bool { return s.rows[i].num >= n })
	return r, r < len(s.rows) && s.rows[r].num == n
}

func (s *worksheet) lookup(at coord) (*cell, int) {
	style := s.colStyles[at.col]
	if r, ok := s.rowIndex(at.row); ok {
		row := &s.rows[r]
		if row.style >= 0 {
			style = row.style
		}
		c := sort.Search(len(row.cells), func(i int) bool { return row.cells[i].at.col >= at.col })
		if c < len(row.cells) && row.cells[c].at.col == at.col {
			return &row.cells[c], row.cells[c].style
		}
	}
	return nil, style
}

func (s *worksheet) addRegion(bounds, reason string, merge bool) error {
	lo, hi, ok := parseBounds(bounds)
	if !ok {
		return unsupported("Invalid range on sheet %s", s.name)
	}
	return s.lockRegion(lo, hi, reason, merge)
}

func (s *worksheet) lockRegion(lo, hi coord, reason string, merge bool) error {
	if len(s.regions) >= 65536 {
		return limit("Too many worksheet regions")
	}
	if merge {
		s.extend(lo)
		s.extend(hi)
	}
	s.regions = append(s.regions, region{first: lo, last: hi, merge: merge, reason: reason})
	return nil
}

func (s *worksheet) restriction(at coord) string {
	// Range metadata stays sparse, including full-column validation rules.
	i := sort.Search(len(s.regions), func(i int) bool { return s.regions[i].first.row > at.row })
	for j := i - 1; j >= 0 && s.regions[j].maxEnd >= at.row; j-- {
		r := &s.regions[j]
		if at.row <= r.last.row && at.col >= r.first.col && at.col <= r.last.col {
			if !r.merge {
				return r.reason
			}
			if at != r.first {
				return "合并区域仅可编辑 " + r.first.String()
			}
		}
	}
	return ""
}

func (b *book) style(el xml.StartElement, key string, fallback int) (int, error) {
	if s := attr(el, key); s != "" {
		id, err := strconv.Atoi(s)
		if err != nil || id < 0 || id >= len(b.formats) {
			return 0, unsupported("Invalid worksheet style index")
		}
		return id, nil
	}
	return fallback, nil
}

type cellParser struct {
	c                               cell
	kind                            string
	v, f, inline                    strings.Builder
	hasValue, hasFormula, hasInline bool
}

func (b *book) parseSheet(ctx context.Context, s *worksheet) error {
	var current *row
	var parser *cellParser
	var last int
	err := walk(ctx, s.raw, "worksheet", mainNS, func(p xmlPath, token xml.Token) error {
		top := p[len(p)-1]
		switch e := token.(type) {
		case xml.StartElement:
			if e.Name.Space != p[0].name.Space {
				switch e.Name.Local {
				case "dataValidations", "dataValidation", "protectedRanges", "sheetProtection", "AlternateContent":
					b.restrict("工作表含无法安全修改的扩展规则")
				}
			}
			switch {
			case p.is("worksheet", "dimension"):
				low, high, ok := parseBounds(attr(e, "ref"))
				if !ok || s.dimension.head != 0 {
					return unsupported("Invalid worksheet dimension")
				}
				s.dimension = top.span
				s.extend(low)
				s.extend(high)
			case p.is("worksheet", "sheetData"):
				if s.data.head != 0 {
					return unsupported("Duplicate worksheet data")
				}
				s.data = top.span
			case p.is("worksheet", "sheetProtection"), p.is("worksheet", "protectedRanges"):
				b.restrict("工作表受保护")
			case p.is("worksheet", "mergeCells", "mergeCell"):
				return s.addRegion(attr(e, "ref"), "", true)
			case p.is("worksheet", "dataValidations", "dataValidation"):
				refs := strings.Fields(attr(e, "sqref"))
				if len(refs) == 0 {
					b.restrict("无法确认数据验证规则的范围")
				}
				for _, ref := range refs {
					if err := s.addRegion(ref, "包含数据验证规则", false); err != nil {
						return err
					}
				}
			case p.is("worksheet", "hyperlinks", "hyperlink"):
				return s.addRegion(attr(e, "ref"), "包含超链接", false)
			case p.is("worksheet", "tableParts", "tablePart"):
				if len(s.tableIDs) >= maxParts {
					return limit("Too many worksheet tables")
				}
				s.tableIDs = append(s.tableIDs, relationshipID(e))
			case p.is("worksheet", "cols", "col") && attr(e, "style") != "":
				start, err1 := strconv.Atoi(attr(e, "min"))
				end, err2 := strconv.Atoi(attr(e, "max"))
				style, err := b.style(e, "style", 0)
				if err != nil || err1 != nil || err2 != nil || start < 1 || end < start || end > lastColumn {
					return unsupported("Invalid worksheet column style")
				}
				if s.colStyles == nil {
					s.colStyles = make(map[int]int)
				}
				for col := start; col <= end; col++ {
					if _, exists := s.colStyles[col]; exists {
						return unsupported("Ambiguous column styles")
					}
					s.colStyles[col] = style
				}
			case p.is("worksheet", "sheetData", "row"):
				idx := last + 1
				var err error
				if n := attr(e, "r"); n != "" {
					idx, err = strconv.Atoi(n)
				}
				if err != nil || idx <= last || idx > lastRow {
					return unsupported("Invalid row order on %s", s.name)
				}
				last = idx
				b.rowCount++
				if b.rowCount > maxRowsIndexed {
					return limit("Too many worksheet records")
				}
				style, err := b.style(e, "s", -1)
				if err != nil {
					return err
				}
				s.rows = append(s.rows, row{num: idx, style: style})
				current = &s.rows[len(s.rows)-1]
			case p.is("worksheet", "sheetData", "row", "c"):
				prev := 0
				if n := len(current.cells); n > 0 {
					prev = current.cells[n-1].at.col
				}
				at := coord{current.num, prev + 1}
				ok := true
				if ref := attr(e, "r"); ref != "" {
					at, ok = parseCoord(ref)
				}
				if !ok || at.row != current.num || at.col <= prev || at.col > lastColumn {
					return unsupported("Invalid cell order on %s", s.name)
				}
				b.cellCount++
				if b.cellCount > maxCells {
					return limit("Too many worksheet cells")
				}
				style := s.colStyles[at.col]
				if current.style >= 0 {
					style = current.style
				}
				style, err := b.style(e, "s", style)
				if err != nil {
					return err
				}
				parser = &cellParser{c: cell{at: at, style: style}, kind: attr(e, "t")}
				for _, a := range e.Attr {
					if a.Name.Space != "" || a.Name.Local != "t" && a.Name.Local != "r" && a.Name.Local != "s" {
						parser.c.restriction = "包含需要保留的单元格元数据"
					}
				}
				s.extend(at)
			case parser != nil:
				switch {
				case p.is("worksheet", "sheetData", "row", "c", "v"):
					if parser.hasValue {
						return unsupported("Duplicate value at %s", parser.c.at)
					}
					parser.hasValue = true
				case p.is("worksheet", "sheetData", "row", "c", "f"):
					if parser.hasFormula {
						return unsupported("Duplicate formula at %s", parser.c.at)
					}
					parser.hasFormula = true
					b.formulas = true
					if len(e.Attr) > 0 {
						parser.c.restriction = "共享、数组或特殊公式只读"
						if ref := attr(e, "ref"); ref != "" {
							if err := s.addRegion(ref, parser.c.restriction, false); err != nil {
								return err
							}
						}
					}
				case p.is("worksheet", "sheetData", "row", "c", "is"):
					if parser.hasInline {
						return unsupported("Duplicate inline text")
					}
					parser.hasInline = true
				case p.is("worksheet", "sheetData", "row", "c", "is", "t"):
				default:
					parser.c.restriction = "富文本或扩展内容只读"
				}
			case len(p) == 3 && p[1].name.Local == "sheetData",
				len(p) == 4 && current != nil && !p.is("worksheet", "sheetData", "row", "extLst"):
				b.restrict("工作表包含不支持的行结构")
			}
		case xml.CharData:
			if parser != nil {
				switch {
				case p.is("worksheet", "sheetData", "row", "c", "v"):
					parser.v.Write(e)
				case p.is("worksheet", "sheetData", "row", "c", "f"):
					parser.f.Write(e)
				case p.is("worksheet", "sheetData", "row", "c", "is", "t"), p.is("worksheet", "sheetData", "row", "c", "is", "r", "t"):
					parser.inline.Write(e)
				}
				if parser.v.Len()+parser.f.Len()+parser.inline.Len() > 256<<10 {
					return limit("Oversized worksheet cell")
				}
			}
		case xml.EndElement:
			switch {
			case p.is("worksheet", "sheetData", "row", "c"):
				c, err := b.finishCell(parser)
				if err != nil {
					return err
				}
				c.xml = top.span
				current.cells = append(current.cells, c)
				parser = nil
			case p.is("worksheet", "sheetData", "row"):
				current.xml = top.span
				current = nil
			case p.is("worksheet", "sheetData"):
				s.data = top.span
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.data.end == 0 {
		return unsupported("Missing worksheet data in %s", s.name)
	}
	s.used = s.high
	return nil
}

func (s *worksheet) indexRegions() {
	slices.SortFunc(s.regions, func(a, b region) int { return a.first.row - b.first.row })
	maxEnd := 0
	for i, r := range s.regions {
		maxEnd = max(maxEnd, r.last.row)
		s.regions[i].maxEnd = maxEnd
	}
}

func (b *book) finishCell(p *cellParser) (cell, error) {
	c := &p.c
	v := value{kind: "blank"}
	s := p.v.String()
	if p.hasInline && (p.kind != "inlineStr" || p.hasFormula || p.hasValue) {
		return cell{}, unsupported("Ambiguous cell at %s", c.at)
	}
	switch p.kind {
	case "", "n":
		if s != "" {
			v = value{kind: "number", text: s}
			if classifyDate(b.formats[c.style]) != notDate {
				v.kind = "date"
			}
			if !validNumber(s) {
				c.restriction = "非常规数值只读"
			}
		}
	case "s":
		idx, err := strconv.Atoi(s)
		if err != nil || idx < 0 || idx >= len(b.shared) || p.hasFormula {
			return cell{}, unsupported("Invalid shared string at %s", c.at)
		}
		v = value{kind: "text", text: b.shared[idx].text}
		c.shared = true
		if b.shared[idx].rich {
			c.restriction = "富文本只读"
		}
	case "inlineStr":
		v = value{kind: "text", text: decodeText(p.inline.String())}
	case "str":
		v = value{kind: "text", text: decodeText(s)}
	case "b":
		v = value{kind: "boolean", text: s}
		if s != "0" && s != "1" && s != "true" && s != "false" {
			c.restriction = "非常规布尔值只读"
		}
	case "d":
		v = value{kind: "date", text: s, iso: true}
	case "e":
		v = value{kind: "text", text: s}
		if !p.hasFormula {
			c.restriction = "错误值只读"
		}
	default:
		c.restriction = "未知的单元格类型"
		v = value{kind: "text", text: s}
	}
	if p.hasFormula {
		if p.f.Len() == 0 {
			c.restriction = "特殊公式只读"
		}
		c.cached = v
		v = value{kind: "formula", text: "=" + p.f.String()}
	}
	c.original = v
	return *c, nil
}
