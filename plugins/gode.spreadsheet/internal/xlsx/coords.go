package xlsx

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
	"github.com/xuri/excelize/v2"
)

const (
	lastRow     = 1_048_576
	lastColumn  = 16_384
	maxParts    = 4096
	maxExpanded = 256 << 20
	maxXML      = 96 << 20
	maxSheets   = 256
)

type coord struct{ row, col int }

func (c coord) String() string {
	name, err := excelize.CoordinatesToCellName(c.col, c.row)
	if err != nil {
		return fmt.Sprintf("R%dC%d", c.row, c.col)
	}
	return name
}

type cellRange struct {
	top, bottom coord
}

func (r cellRange) contains(at coord) bool {
	return at.row >= r.top.row && at.row <= r.bottom.row && at.col >= r.top.col && at.col <= r.bottom.col
}

type lockedRange struct {
	area   cellRange
	reason string
}

func column(n int) string {
	name, err := excelize.ColumnNumberToName(n)
	if err != nil {
		return ""
	}
	return name
}

// parseCoord parses an A1-style cell coordinate (optional $ anchors) and
// verifies it falls within Excel's 1..1048576 × A..XFD grid.
func parseCoord(raw string) (coord, bool) {
	s := strings.ReplaceAll(raw, "$", "")
	if s == "" {
		return coord{}, false
	}
	col, row, err := excelize.CellNameToCoordinates(s)
	if err != nil || row < 1 || row > lastRow || col < 1 || col > lastColumn {
		return coord{}, false
	}
	return coord{row: row, col: col}, true
}

func parseRange(raw string) (cellRange, bool) {
	left, right, ok := strings.Cut(strings.TrimSpace(raw), ":")
	a, okA := parseCoord(left)
	if !okA {
		return cellRange{}, false
	}
	if !ok {
		return cellRange{top: a, bottom: a}, true
	}
	b, okB := parseCoord(right)
	if !okB {
		return cellRange{}, false
	}
	if a.row > b.row {
		a.row, b.row = b.row, a.row
	}
	if a.col > b.col {
		a.col, b.col = b.col, a.col
	}
	return cellRange{top: a, bottom: b}, true
}

func fail(code int, format string, args ...any) error {
	return &gp.RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func unsupported(format string, args ...any) error { return fail(gp.CodeUnsupported, format, args...) }
func invalid(format string, args ...any) error     { return fail(gp.CodeValidation, format, args...) }
func limit(format string, args ...any) error       { return fail(gp.CodeLimit, format, args...) }

func validNumber(s string) bool {
	if s == "" || strings.TrimSpace(s) != s {
		return false
	}
	n, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func validText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == 0 || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0xFFFE || r == 0xFFFF {
			return false
		}
	}
	return true
}

func isDateStyle(f *excelize.File, sheet, axis string) bool {
	styleID, err := f.GetCellStyle(sheet, axis)
	if err != nil || styleID == 0 {
		return false
	}
	st, err := f.GetStyle(styleID)
	if err != nil || st == nil {
		return false
	}
	if st.NumFmt >= 14 && st.NumFmt <= 22 || st.NumFmt >= 45 && st.NumFmt <= 47 {
		return true
	}
	if st.CustomNumFmt != nil {
		return isDateFormatCode(*st.CustomNumFmt)
	}
	return false
}

// isDateFormatCode reports whether a custom Excel number format string formats
// a calendar date or time-of-day (ignoring elapsed duration brackets like [h]).
func isDateFormatCode(code string) bool {
	if code == "" {
		return false
	}
	first, _, _ := strings.Cut(code, ";")
	var b strings.Builder
	inQuote := false
	inBracket := false
	esc := false
	for i := 0; i < len(first); i++ {
		ch := first[i]
		if esc {
			esc = false
			continue
		}
		if ch == '\\' {
			esc = true
			continue
		}
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if ch == '[' {
			inBracket = true
			continue
		}
		if ch == ']' {
			inBracket = false
			continue
		}
		if inBracket {
			continue
		}
		b.WriteByte(ch)
	}
	cleaned := strings.ToLower(b.String())
	if strings.ContainsAny(cleaned, "0#?") && !strings.ContainsAny(cleaned, "ydhs") {
		return false
	}
	return strings.ContainsAny(cleaned, "ydhms")
}

// parseDateInput accepts an Excel serial number or common ISO date/datetime
// strings and returns the Excel serial float64 value.
func parseDateInput(raw string, date1904 bool) (float64, error) {
	s := strings.TrimSpace(raw)
	if validNumber(s) {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("日期序列值不能为负数")
		}
		return n, nil
	}
	layouts := []string{
		"2006-01-02",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.999999999",
		time.RFC3339,
		"2006/01/02",
		"2006/01/02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			serial, err := timeToExcelSerial(t.UTC(), date1904)
			if err != nil {
				return 0, fmt.Errorf("日期超出 Excel 支持范围")
			}
			return serial, nil
		}
	}
	// Time-of-day only (HH:MM or HH:MM:SS[.fff])
	for _, layout := range []string{"15:04:05.999999999", "15:04:05", "15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			secs := float64(t.Hour()*3600+t.Minute()*60+t.Second()) + float64(t.Nanosecond())/1e9
			return secs / 86400.0, nil
		}
	}
	return 0, fmt.Errorf("请输入有效日期（如 2024-01-01）或 Excel 日期序列值")
}

func timeToExcelSerial(t time.Time, date1904 bool) (float64, error) {
	if t.Year() > 9999 {
		return 0, fmt.Errorf("year out of range")
	}
	epoch := time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
	if date1904 {
		epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	days := int(day.Sub(epoch) / (24 * time.Hour))
	if !date1904 && days >= 60 {
		// Excel 1900 date system includes the historical phantom 1900-02-29 leap day.
		days++
	}
	if days < 0 || (!date1904 && days < 1) {
		return 0, fmt.Errorf("date before Excel epoch")
	}
	frac := (float64(t.Hour()*3600+t.Minute()*60+t.Second()) + float64(t.Nanosecond())/1e9) / 86400.0
	return float64(days) + frac, nil
}
