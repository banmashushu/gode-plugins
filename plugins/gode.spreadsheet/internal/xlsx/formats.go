package xlsx

import (
	"context"
	"encoding/xml"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

type sharedString struct {
	text string
	rich bool
}

func (b *book) loadTables(ctx context.Context, rels map[string]relationship) error {
	ss, err := targetFor(rels, "sharedStrings", false)
	if err != nil {
		return err
	}
	if ss != "" {
		b.sharedName = ss
		b.sharedXML, err = b.read(ctx, ss)
		if err != nil {
			return err
		}
		var text strings.Builder
		var rich bool
		err = walk(ctx, b.sharedXML, "sst", mainNS, func(p xmlPath, t xml.Token) error {
			switch t.(type) {
			case xml.StartElement:
				switch {
				case p.is("sst"):
					b.sharedTag = p[0].span
				case p.is("sst", "si"):
					text.Reset()
					rich = false
				case len(p) == 3 && p[1].name.Local == "si" && !p.is("sst", "si", "t"):
					rich = true
				}
			case xml.CharData:
				if p.is("sst", "si", "t") || p.is("sst", "si", "r", "t") {
					text.Write(t.(xml.CharData))
					if text.Len() > 256<<10 {
						return limit("Shared string is too large")
					}
				}
			case xml.EndElement:
				if p.is("sst", "si") {
					if len(b.shared) >= maxCells {
						return limit("Too many shared strings")
					}
					b.shared = append(b.shared, sharedString{decodeText(text.String()), rich})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	name, err := targetFor(rels, "styles", false)
	if err != nil {
		return err
	}
	if name != "" {
		raw, err := b.read(ctx, name)
		if err != nil {
			return err
		}
		custom := map[int]string{}
		err = walk(ctx, raw, "styleSheet", mainNS, func(p xmlPath, t xml.Token) error {
			e, ok := t.(xml.StartElement)
			if !ok {
				return nil
			}
			switch {
			case p.is("styleSheet", "numFmts", "numFmt"):
				id, err := strconv.Atoi(attr(e, "numFmtId"))
				if err != nil || id < 0 || id > 65535 || len(attr(e, "formatCode")) > 4096 {
					return unsupported("Invalid custom number format")
				}
				custom[id] = attr(e, "formatCode")
			case p.is("styleSheet", "cellXfs", "xf"):
				if len(b.formats) >= 65536 {
					return limit("Too many Excel styles")
				}
				id := 0
				if s := attr(e, "numFmtId"); s != "" {
					var err error
					id, err = strconv.Atoi(s)
					if err != nil || id < 0 {
						return unsupported("Invalid number format")
					}
				}
				code, ok := custom[id]
				if !ok {
					code = builtinFormat(id)
				}
				b.formats = append(b.formats, code)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(b.formats) == 0 {
		b.formats = []string{""}
	}
	return nil
}

// A literal escape in a text field must survive an Excel save/reopen.
// Decode a single pass, so _x005F_x0041_ represents the text "_x0041_".
func escapeRune(s string) (rune, bool) {
	if len(s) < 7 || s[0] != '_' || (s[1] != 'x' && s[1] != 'X') || s[6] != '_' {
		return 0, false
	}
	v, err := strconv.ParseUint(s[2:6], 16, 16)
	return rune(v), err == nil
}

func decodeText(s string) string {
	if !strings.Contains(s, "_x") && !strings.Contains(s, "_X") {
		return s
	}
	var b strings.Builder
	for len(s) > 0 {
		r, ok := escapeRune(s)
		if !ok {
			b.WriteByte(s[0])
			s = s[1:]
			continue
		}
		s = s[7:]
		if utf16.IsSurrogate(r) {
			if low, ok := escapeRune(s); ok && utf16.DecodeRune(r, low) != utf8.RuneError {
				r = utf16.DecodeRune(r, low)
				s = s[7:]
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func encodeText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if _, ok := escapeRune(s[i:]); ok {
			b.WriteString("_x005F_")
		} else {
			b.WriteByte(s[i])
		}
	}
	return escape(b.String())
}

func builtinFormat(id int) string {
	switch id {
	case 1:
		return "0"
	case 2:
		return "0.00"
	case 3:
		return "#,##0"
	case 4:
		return "#,##0.00"
	case 9:
		return "0%"
	case 10:
		return "0.00%"
	case 14, 15, 16, 17, 27, 28, 29, 30, 31, 34, 35, 36, 50, 51, 52, 53, 54, 55, 56, 57, 58:
		return "yyyy-mm-dd"
	case 18, 19, 20, 21, 32, 33, 45, 47:
		return "hh:mm:ss"
	case 22:
		return "yyyy-mm-dd hh:mm:ss"
	}
	return ""
}

var digits = regexp.MustCompile(`^(#,##)?(0{1,32})(?:\.(0{1,20}))?(%?)$`)
var decimal = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([Ee][+-]?[0-9]+)?$`)

func validNumber(raw string) bool {
	if len(raw) > 128 || !decimal.MatchString(raw) {
		return false
	}
	n, err := strconv.ParseFloat(raw, 64)
	return err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
}

// Use the original decimal for editing and storage. Display only a common
// subset of Excel formats. Unknown custom formats remain untouched in ZIP.
func numberLabel(raw, format string) string {
	m := digits.FindStringSubmatch(format)
	if m == nil || !validNumber(raw) {
		return raw
	}
	num, ok := new(big.Rat).SetString(raw)
	if !ok {
		return raw
	}
	if m[4] != "" {
		num.Mul(num, big.NewRat(100, 1))
	}
	s := num.FloatString(len(m[3]))
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign = "-"
		s = s[1:]
	}
	intPart, fraction, hasFraction := strings.Cut(s, ".")
	if extra := len(m[2]) - len(intPart); extra > 0 {
		intPart = strings.Repeat("0", extra) + intPart
	}
	if m[1] != "" {
		for i := len(intPart) - 3; i > 0; i -= 3 {
			intPart = intPart[:i] + "," + intPart[i:]
		}
	}
	if hasFraction {
		intPart += "." + fraction
	}
	return sign + intPart + m[4]
}

type dateFormat int

const (
	notDate dateFormat = iota
	dateOnly
	timeOnly
	dateTime
)

func classifyDate(format string) dateFormat {
	date, clock := false, false
	quoted, bracket, skip := false, false, false
	format = strings.ToLower(format)
	bracketStart := 0
	for i, r := range format {
		switch {
		case skip:
			skip = false
		case r == '"':
			quoted = !quoted
		case quoted:
			continue
		case r == '\\' || r == '_' || r == '*':
			skip = true
		case r == '[':
			bracket = true
			bracketStart = i + 1
		case r == ']':
			if bracket {
				switch format[bracketStart:i] {
				case "h", "hh", "m", "mm", "s", "ss":
					// Elapsed times may span many days. A time-of-day label
					// would silently wrap them at midnight.
					return notDate
				}
			}
			bracket = false
		case bracket:
			continue
		case r == ';':
			return notDate
		case r == 'y' || r == 'd':
			date = true
		case r == 'h' || r == 's':
			clock = true
		}
	}
	switch {
	case date && clock:
		return dateTime
	case date:
		return dateOnly
	case clock:
		return timeOnly
	}
	return notDate
}

func excelBase(is1904 bool) time.Time {
	if is1904 {
		return time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
}

// Exclusive end of 9999-12-31 in the two Excel calendars.
func dateLimit(is1904 bool) float64 {
	if is1904 {
		return 2957004
	}
	return 2958466
}

func dateLabel(raw string, format dateFormat, is1904 bool) string {
	if !validNumber(raw) {
		return raw
	}
	v, _ := strconv.ParseFloat(raw, 64)
	if v < 0 || v >= dateLimit(is1904) {
		return raw
	}
	day := int(v)
	seconds := 0
	if format != dateOnly {
		seconds = int(math.Round((v - float64(day)) * 86400))
		if seconds == 86400 {
			day++
			seconds = 0
		}
	}
	leapBug := !is1904 && day == 60
	if !is1904 && day > 60 {
		day--
	}
	stamp := excelBase(is1904).AddDate(0, 0, day).Add(time.Duration(seconds) * time.Second)
	date := stamp.Format("2006-01-02")
	if leapBug {
		date = "1900-02-29"
	}
	switch format {
	case dateOnly:
		return date
	case timeOnly:
		return stamp.Format("15:04:05")
	case dateTime:
		return date + " " + stamp.Format("15:04:05")
	}
	return raw
}

func parseDate(raw string, format dateFormat, is1904 bool) (string, error) {
	if validNumber(raw) {
		n, _ := strconv.ParseFloat(raw, 64)
		if n >= 0 && n < dateLimit(is1904) {
			return raw, nil
		}
	}
	if !is1904 && raw == "1900-02-29" {
		return "60", nil
	}
	if format == timeOnly {
		for _, layout := range []string{"15:04:05", "15:04"} {
			if t, err := time.Parse(layout, raw); err == nil {
				seconds := float64(t.Hour()*3600+t.Minute()*60+t.Second()) + float64(t.Nanosecond())/1e9
				return strconv.FormatFloat(seconds/86400, 'f', -1, 64), nil
			}
		}
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			diff := t.Unix() - excelBase(is1904).Unix()
			if diff < 0 {
				break
			}
			if !is1904 && diff >= 60*86400 {
				diff += 86400
			}
			days := float64(diff/86400) + (float64(diff%86400)+float64(t.Nanosecond())/1e9)/86400
			if days >= dateLimit(is1904) {
				break
			}
			return strconv.FormatFloat(days, 'f', -1, 64), nil
		}
	}
	return "", invalid("日期应为有效的 YYYY-MM-DD、日期时间或 Excel 序列值")
}
