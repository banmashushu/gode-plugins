package main

import (
	"bufio"
	"context"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Index records, not individual cells. A record and its terminator are
// immutable slices of the snapshot, including quotes and embedded CRLF.
type record struct {
	raw, ending string
	width       int
}

const (
	maxRows = 1 << 20
	maxCols = 1 << 14
)

// fieldLength stops just before a separator or a record terminator. Only a
// quote at the start of a field can open a quoted value. Bare quotes and
// characters after a closing quote make a lossless edit ambiguous.
func fieldLength(s string, sep byte) (int, bool) {
	if len(s) > 0 && s[0] == '"' {
		for i := 1; i < len(s); i++ {
			if s[i] != '"' {
				continue
			}
			i++
			if i == len(s) || s[i] == sep || s[i] == '\n' || s[i] == '\r' {
				return i, true
			}
			if s[i] != '"' {
				return 0, false
			}
		}
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case sep, '\r', '\n':
			return i, true
		case '"':
			return 0, false
		}
	}
	return len(s), true
}

func value(raw string) string {
	if len(raw) != 0 && raw[0] == '"' {
		return strings.ReplaceAll(raw[1:len(raw)-1], `""`, `"`)
	}
	return raw
}

func (d *sheet) parse(ctx context.Context, text string) error {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return problem(gp.CodeUnsupported, "Expected UTF-8 text without NUL bytes")
	}
	if strings.HasPrefix(text, "\ufeff") {
		d.bom = "\ufeff"
		text = text[len(d.bom):]
	}
	d.original = text
	d.sizeBound = int64(len(d.bom) + len(text))
	// Count LF cheaply, but cap speculative capacity for multiline fields.
	d.records = make([]record, 0, min(1+strings.Count(text, "\n"), 1<<17))
	width := 0
	for len(text) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(d.records) > maxRows {
			return problem(gp.CodeLimit, "Too many rows")
		}
		r := record{}
		end := 0
		for {
			n, ok := fieldLength(text[end:], d.sep)
			if !ok {
				return problem(gp.CodeUnsupported, "Invalid quoting at record %d, field %d. Use the source editor", len(d.records)+1, r.width+1)
			}
			r.width++
			if r.width > maxCols {
				return problem(gp.CodeLimit, "Too many columns")
			}
			end += n
			if end == len(text) || text[end] != d.sep {
				break
			}
			end++
		}
		r.raw = text[:end]
		text = text[end:]
		if len(text) > 0 {
			n := 1
			if strings.HasPrefix(text, "\r\n") {
				n = 2
			}
			r.ending = text[:n]
			text = text[n:]
			if d.newline == "" {
				d.newline = r.ending
			}
		}
		d.records = append(d.records, r)
		width = max(width, r.width)
	}
	if d.newline == "" {
		d.newline = "\n"
	}
	d.rows = ids(max(0, len(d.records)-1))
	d.cols = ids(width)
	d.originalCols = width
	d.lastRow, d.lastCol = len(d.rows), len(d.cols)
	d.edited = make(map[int]map[int]string)
	d.frontier = "initial"
	return ctx.Err()
}

func ids(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

func (d *sheet) record(row int) record {
	if row < len(d.records) {
		return d.records[row]
	}
	return record{}
}

// Original column IDs remain in increasing order, including after structural
// edits. Scan the record once, reusing the caller's scratch space across rows.
func (d *sheet) sourceFields(row int, cols []int, dst []string) {
	r := d.record(row)
	next := 1
	for i, id := range cols {
		dst[i] = ""
		if id > r.width {
			continue
		}
		for next <= id {
			n, _ := fieldLength(r.raw, d.sep)
			dst[i] = r.raw[:n]
			r.raw = r.raw[min(n+1, len(r.raw)):]
			next++
		}
	}
}

func (d *sheet) fields(row int, cols []int, dst []string) {
	d.sourceFields(row, cols, dst)
	if edits := d.edited[row]; len(edits) != 0 {
		for i, col := range cols {
			if raw, ok := edits[col]; ok {
				dst[i] = raw
			}
		}
	}
}

// A full-table scan needs only the prefix occupied by each ragged record.
// Compute the surviving prefix for each original width once, then extend it
// to include edits. Blank inserted columns matter for output, not filtering.
func (d *sheet) rowWidths(output bool) func(int) int {
	prefix := make([]int, d.originalCols+1)
	var positions map[int]int
	if len(d.edited) > 0 {
		positions = make(map[int]int, len(d.cols))
	}
	for i, col := range d.cols {
		if col <= d.originalCols {
			prefix[col] = i + 1
		} else if output {
			prefix[0] = i + 1
		}
		if positions != nil {
			positions[col] = i + 1
		}
	}
	for i := 1; i < len(prefix); i++ {
		prefix[i] = max(prefix[i], prefix[i-1])
	}
	return func(row int) int {
		if output && row >= len(d.records) {
			return len(d.cols)
		}
		n := prefix[d.record(row).width]
		for col := range d.edited[row] {
			n = max(n, positions[col])
		}
		return n
	}
}

func (d *sheet) encode(s, original string) string {
	if strings.HasPrefix(original, `"`) || strings.ContainsAny(s, "\r\n\"") || strings.IndexByte(s, d.sep) >= 0 || strings.HasPrefix(s, "\ufeff") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func (d *sheet) Serialize(ctx context.Context, revision uint64, out io.Writer) error {
	if d.readOnly {
		return problem(gp.CodeForbidden, "Read-only spreadsheet")
	}
	if d.revision != revision {
		return problem(gp.CodeStale, "Stale revision")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.state().StateID == "initial" {
		if _, err := io.WriteString(out, d.bom); err != nil {
			return err
		}
		_, err := io.WriteString(out, d.original)
		return err
	}
	return d.write(ctx, out)
}

func (d *sheet) write(ctx context.Context, out io.Writer) error {
	w := bufio.NewWriterSize(out, 32<<10)
	if _, err := w.WriteString(d.bom); err != nil {
		return err
	}
	if len(d.cols) == 0 {
		return w.Flush()
	}
	fields := make([]string, len(d.cols))
	rowWidth := d.rowWidths(true)
	sameColumns := len(d.cols) == d.originalCols
	for i, col := range d.cols {
		sameColumns = sameColumns && col == i+1
	}
	trailing := len(d.records) > 0 && d.records[len(d.records)-1].ending != ""
	var previous string
	for i := 0; i <= len(d.rows); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := 0
		if i > 0 {
			row = d.rows[i-1]
		}
		rec := d.record(row)
		eol := rec.ending
		// The former separator of a newly final row must not become a
		// trailing newline in a file that originally had none.
		if i == len(d.rows) && !trailing {
			eol = ""
		} else if eol == "" {
			eol = d.newline
		}
		// A final empty record needs a token. An empty line between a lone
		// CR and a lone LF would otherwise collapse into one CRLF.
		quoteEmpty := eol == "" || previous == "\r" && eol == "\n"
		extend := row == 0 && d.needHeaderPadding()
		if row < len(d.records) && sameColumns && len(d.edited[row]) == 0 && !extend {
			if quoteEmpty && rec.raw == "" {
				rec.raw = `""`
			}
			if _, err := w.WriteString(rec.raw); err != nil {
				return err
			}
		} else {
			width := rowWidth(row)
			if extend {
				width = len(d.cols)
			}
			d.fields(row, d.cols[:width], fields[:width])
			// Moving a literal U+FEFF into byte zero must not make it a BOM.
			if row == 0 && d.bom == "" && strings.HasPrefix(fields[0], "\ufeff") {
				fields[0] = d.encode(fields[0], "")
			}
			if quoteEmpty && (width == 0 || width == 1 && fields[0] == "") {
				fields[0] = `""`
				width = 1
			}
			for j, raw := range fields[:width] {
				if j != 0 {
					if err := w.WriteByte(d.sep); err != nil {
						return err
					}
				}
				if _, err := w.WriteString(raw); err != nil {
					return err
				}
			}
		}
		previous = eol
		if _, err := w.WriteString(eol); err != nil {
			return err
		}
	}
	return w.Flush()
}

// A ragged header can be shorter than the grid. If the only surviving
// evidence of a column was just deleted, persist it as a blank heading.
func (d *sheet) needHeaderPadding() bool {
	last := d.cols[len(d.cols)-1]
	if d.present(0, last) {
		return false
	}
	return !slices.ContainsFunc(d.rows, func(row int) bool { return d.present(row, last) })
}

func (d *sheet) present(row, col int) bool {
	if col > d.originalCols || row >= len(d.records) || d.records[row].width >= col {
		return true
	}
	_, ok := d.edited[row][col]
	return ok
}

// The normal edit path only adds a conservative bound for inserted fields,
// padding and new records. Near the SDK limit, measure the staged output
// through the same encoder before committing the edit or changing any view.
func (d *sheet) measure(ctx context.Context, c *change) error {
	c.beforeSize = d.sizeBound
	padded := len(c.cells) + 2
	// Both insertions and deletions can grow every record. Deleting
	// a column can leave blank rows that require explicit quotes.
	if c.col.id != 0 {
		padded += len(d.rows)
	}
	c.afterSize = d.sizeBound + int64(c.bytes) + int64(padded)*int64(len(d.cols)+4)
	if c.afterSize <= gp.MaxDocumentBytes {
		return nil
	}
	// Reject impossible sparse expansions before materializing tens of
	// millions of separators. Every full row requires at least width-1.
	if width := len(d.cols); width > 1 {
		var full int64
		for _, row := range d.rows {
			if d.present(row, d.cols[width-1]) {
				full++
			}
		}
		if full*int64(width-1) > gp.MaxDocumentBytes {
			return problem(gp.CodeLimit, "Edit would exceed the document size limit")
		}
	}
	var total byteCount
	if err := d.write(ctx, &total); err != nil {
		return err
	}
	c.afterSize = int64(total)
	return nil
}

type byteCount int64

func (n *byteCount) Write(data []byte) (int, error) {
	*n += byteCount(len(data))
	if *n > gp.MaxDocumentBytes {
		return 0, problem(gp.CodeLimit, "Edit would exceed the document size limit")
	}
	return len(data), nil
}
