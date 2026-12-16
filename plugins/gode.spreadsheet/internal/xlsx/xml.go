// Package xlsx implements a native, document-scoped spreadsheet provider.
// It indexes SpreadsheetML in the original ZIP, without converting sheets
// into a rectangular matrix or round-tripping unknown XML through a DOM.
package xlsx

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const (
	mainNS         = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	strictNS       = "http://purl.oclc.org/ooxml/spreadsheetml/main"
	officeNS       = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	strictOfficeNS = "http://purl.oclc.org/ooxml/officeDocument/relationships"
	relsNS         = "http://schemas.openxmlformats.org/package/2006/relationships"
	contentNS      = "http://schemas.openxmlformats.org/package/2006/content-types"
)

func fail(code int, f string, args ...any) error {
	return &gp.RPCError{Code: code, Message: fmt.Sprintf(f, args...)}
}
func unsupported(f string, args ...any) error { return fail(gp.CodeUnsupported, f, args...) }
func invalid(f string, args ...any) error     { return fail(gp.CodeValidation, f, args...) }
func limit(f string, args ...any) error       { return fail(gp.CodeLimit, f, args...) }

// Exact byte boundaries of a validated element. head and tail coincide for
// empty-element tags. All offsets refer to the original immutable part.
type span struct{ start, head, tail, end int }

func (s span) empty(b []byte) bool     { return s.head >= 2 && b[s.head-2] == '/' }
func (s span) opening(b []byte) string { return string(b[s.start:s.head]) }
func (s span) prefix(b []byte) string {
	name := b[s.start+1 : s.head]
	for i, c := range name {
		switch c {
		case ':':
			return string(name[:i+1])
		case ' ', '\t', '\n', '\r', '/', '>':
			return ""
		}
	}
	return ""
}

type frame struct {
	name xml.Name
	span
}
type xmlPath []frame

func (p xmlPath) is(names ...string) bool {
	if len(p) != len(names) {
		return false
	}
	for i, n := range names {
		if p[i].name.Local != n || p[i].name.Space != p[0].name.Space {
			return false
		}
	}
	return true
}

func walk(ctx context.Context, b []byte, root, namespace string, visit func(xmlPath, xml.Token) error) error {
	d := xml.NewDecoder(bytes.NewReader(b))
	stack := make(xmlPath, 0, 12)
	seen := false
	for n := 0; ; n++ {
		if n&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		pos := int(d.InputOffset())
		tok, err := d.Token()
		if err == io.EOF {
			if !seen || len(stack) > 0 {
				return unsupported("Missing or incomplete %s", root)
			}
			return ctx.Err()
		}
		if err != nil {
			return unsupported("Invalid %s XML at byte %d", root, pos)
		}
		end := int(d.InputOffset())
		switch t := tok.(type) {
		case xml.Directive:
			return unsupported("Unsupported XML declaration inside %s", root)
		case xml.StartElement:
			if len(stack) >= 96 || len(t.Attr) > 512 {
				return limit("Excessive nesting or attributes in %s", root)
			}
			if len(stack) == 0 {
				if seen || t.Name.Local != root || t.Name.Space != namespace && !(namespace == mainNS && t.Name.Space == strictNS) {
					return unsupported("Unexpected %s part or namespace", root)
				}
				seen = true
			}
			for i, a := range t.Attr {
				for _, before := range t.Attr[:i] {
					if before.Name == a.Name {
						return unsupported("Duplicate %s attribute", a.Name.Local)
					}
				}
			}
			stack = append(stack, frame{name: t.Name, span: span{start: pos, head: end}})
		case xml.EndElement:
			top := &stack[len(stack)-1]
			top.tail, top.end = pos, end
		case xml.CharData:
			if len(stack) == 0 {
				if len(bytes.TrimSpace(bytes.TrimPrefix(t, []byte("\xef\xbb\xbf")))) != 0 {
					return unsupported("Unexpected text outside %s", root)
				}
				continue
			}
		default:
			continue
		}
		if err := visit(stack, tok); err != nil {
			return err
		}
		if _, ok := tok.(xml.EndElement); ok {
			stack = stack[:len(stack)-1]
		}
	}
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Only ever used on a start tag already consumed by encoding/xml. Match
// unqualified attributes by their full name, respecting quote boundaries.
// nil removes the attribute. Preserve spacing, order and unrelated namespaces.
func patchAttr(tag, name string, value *string) string {
	i := strings.IndexAny(tag, " \t\r\n/>")
	for i >= 0 && i < len(tag) {
		left := i
		for i < len(tag) && xmlSpace(tag[i]) {
			i++
		}
		if i == len(tag) || tag[i] == '/' || tag[i] == '>' {
			break
		}
		start := i
		for i < len(tag) && tag[i] != '=' && !xmlSpace(tag[i]) {
			i++
		}
		key := tag[start:i]
		for i < len(tag) && (xmlSpace(tag[i]) || tag[i] == '=') {
			i++
		}
		if i >= len(tag) {
			break
		}
		q := tag[i]
		i++
		j := strings.IndexByte(tag[i:], q)
		if j < 0 {
			break
		}
		if key == name {
			if value == nil {
				return tag[:left] + tag[i+j+1:]
			}
			return tag[:i] + escape(*value) + tag[i+j:]
		}
		i += j + 1
	}
	if value == nil {
		return tag
	}
	end := len(tag) - 1
	if tag[end-1] == '/' {
		end--
	}
	return tag[:end] + " " + name + `="` + escape(*value) + `"` + tag[end:]
}

func setAttr(tag, name, value string) string { return patchAttr(tag, name, &value) }
func xmlSpace(b byte) bool                   { return b == ' ' || b == '\t' || b == '\r' || b == '\n' }

// An untouched token is never re-encoded, even if the same part is edited.
type replacement struct {
	start, end int
	text       string
}
