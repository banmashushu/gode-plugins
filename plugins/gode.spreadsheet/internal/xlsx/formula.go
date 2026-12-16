package xlsx

import (
	"errors"
	"strings"
	"unicode/utf16"
)

// This is an input guard for a deliberately limited subset, not a formula
// engine. Existing expressions are left byte-for-byte intact unless edited.
// New expressions may use in-workbook A1 references, constants and common
// Excel functions. Never resolve links, invoke macros or calculate here.
const functions = " ABS AND AVERAGE AVERAGEIF AVERAGEIFS CEILING CHOOSE COLUMN COLUMNS CONCATENATE COUNT COUNTA COUNTBLANK COUNTIF COUNTIFS DATE DAY DAYS EXACT FALSE FIND FLOOR HLOOKUP HOUR IF IFERROR IFNA INDEX INT ISBLANK ISERROR ISNUMBER ISTEXT LEFT LEN LOWER MATCH MAX MEDIAN MID MIN MINUTE MOD MONTH NOT NOW OR POWER PRODUCT PROPER RAND RANK REPLACE RIGHT ROUND ROUNDDOWN ROUNDUP ROW ROWS SEARCH SECOND SQRT STDEV SUBSTITUTE SUBTOTAL SUM SUMIF SUMIFS SUMPRODUCT TEXT TIME TODAY TRIM TRUE UPPER VALUE VLOOKUP WEEKDAY YEAR "

func checkFormula(raw string, sheetNames map[string]bool) error {
	invalid := errors.New("公式须以 = 开头，支持工作簿内 A1 引用、算术和常用函数")
	if len(raw) < 2 || raw[0] != '=' || len(raw) > 32768 || len(utf16.Encode([]rune(raw))) > 8192 {
		return invalid
	}
	s := raw[1:]
	var stack []bool // true for a function argument list
	needValue := true
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if len(s) == 0 {
			break
		}
		if len(stack) > 64 {
			return invalid
		}
		if !needValue {
			switch s[0] {
			case ')':
				if len(stack) == 0 {
					return invalid
				}
				stack = stack[:len(stack)-1]
			case ',':
				if len(stack) == 0 || !stack[len(stack)-1] {
					return invalid
				}
				needValue = true
			case '%':
			case '<', '>':
				if len(s) > 1 && (s[1] == '=' || s[:2] == "<>") {
					s = s[1:]
				}
				needValue = true
			case '+', '-', '*', '/', '^', '&', '=', ':':
				needValue = true
			default:
				return invalid
			}
			s = s[1:]
			continue
		}
		switch s[0] {
		case '+', '-':
			s = s[1:]
			continue
		case '(':
			stack = append(stack, false)
			s = s[1:]
			continue
		case '"':
			end := quotedEnd(s)
			if end < 0 {
				return invalid
			}
			s = s[end:]
		default:
			if s[0] == '.' || s[0] >= '0' && s[0] <= '9' {
				n := 0
				for n < len(s) && ((s[n] >= '0' && s[n] <= '9') || s[n] == '.') {
					n++
				}
				if n < len(s) && (s[n] == 'e' || s[n] == 'E') {
					n++
					if n < len(s) && (s[n] == '+' || s[n] == '-') {
						n++
					}
					for n < len(s) && s[n] >= '0' && s[n] <= '9' {
						n++
					}
				}
				if !validNumber(s[:n]) {
					return invalid
				}
				s = s[n:]
			} else {
				n := wordLength(s)
				if s[0] == '\'' {
					n = quotedEnd(s)
					if n < 3 || strings.ContainsAny(s[:n], "[]|:") || n >= len(s) || s[n] != '!' {
						return invalid
					}
				}
				if n == 0 {
					return invalid
				}
				word := s[:n]
				s = s[n:]
				if strings.HasPrefix(s, "!") {
					title := word
					if word[0] == '\'' {
						title = strings.ReplaceAll(word[1:len(word)-1], "''", "'")
					}
					if !sheetNames[strings.ToLower(title)] {
						return errors.New("公式只能引用当前工作簿中已有的工作表")
					}
					s = s[1:]
					n = wordLength(s)
					if _, ok := parseCoord(s[:n]); !ok {
						return invalid
					}
					s = s[n:]
				} else if strings.HasPrefix(s, "(") {
					if !strings.Contains(functions, " "+strings.ToUpper(word)+" ") {
						return invalid
					}
					s = s[1:]
					if !strings.HasPrefix(s, ")") {
						stack = append(stack, true)
						continue
					}
					s = s[1:]
				} else if _, ok := parseCoord(word); !ok && !strings.EqualFold(word, "TRUE") && !strings.EqualFold(word, "FALSE") {
					return invalid
				}
			}
		}
		needValue = false
	}
	if needValue || len(stack) != 0 {
		return invalid
	}
	return nil
}

func quotedEnd(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] != s[0] {
			continue
		}
		if i+1 == len(s) || s[i+1] != s[0] {
			return i + 1
		}
		i++
	}
	return -1
}

func wordLength(s string) int {
	for i, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$' || c >= 128 {
			continue
		}
		return i
	}
	return len(s)
}
