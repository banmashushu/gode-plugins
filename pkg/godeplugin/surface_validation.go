package godeplugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidSurfaceID accepts opaque identifiers, never paths to be interpreted
// by the host. No identifier is authority to act on a different session.
func ValidSurfaceID(id string) bool {
	return id != "" && len(id) <= 256 && strings.TrimSpace(id) == id && utf8.ValidString(id) && strings.IndexFunc(id, unicode.IsControl) < 0
}

func viewError(code int, format string, args ...any) error {
	return &RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func validTone(tone string) bool {
	switch tone {
	case "", "default", "muted", "accent", "success", "warning", "error":
		return true
	}
	return false
}

// ValidateView is used at both ends of the wire. Never partially render a
// malformed form: an omitted field can change the meaning of a later edit.
func ValidateView(view ViewResult) error {
	if view.Root == nil || view.ViewVersion == 0 || view.ViewVersion > 1<<53-1 || view.Revision > 1<<53-1 {
		return viewError(CodeValidation, "Invalid native view or version")
	}
	seen := make(map[string]bool)
	var visit func(*Node, int) error
	visit = func(n *Node, depth int) error {
		if n.Props.Data != nil {
			return viewError(CodeValidation, "Native controls cannot contain page data")
		}
		if depth > MaxViewDepth || len(seen) >= MaxViewNodes {
			return viewError(CodeLimit, "Native view exceeds node or depth limit")
		}
		if !ValidSurfaceID(n.ID) || seen[n.ID] {
			return viewError(CodeValidation, "Invalid or repeated control ID %q", n.ID)
		}
		seen[n.ID] = true
		p := n.Props
		if !validTone(p.Tone) {
			return viewError(CodeValidation, "Unknown tone on %s", n.ID)
		}
		if !(p.Gap >= 0 && p.Gap <= 64 && p.Padding >= 0 && p.Padding <= 64 && p.Grow >= 0 && p.Grow <= 100) {
			return viewError(CodeValidation, "Invalid layout for %s", n.ID)
		}
		event := ""
		var options []Option
		var selected string
		switch n.Type {
		case "column", "row", "text":
		case "button":
			event = "activate"
			if strings.TrimSpace(p.Text) == "" {
				return viewError(CodeValidation, "Missing button label on %s", n.ID)
			}
		case "input", "select":
			v, ok := p.Value.(string)
			if !ok {
				return viewError(CodeValidation, "Expected string value on %s", n.ID)
			}
			event = "change"
			if n.Type == "select" {
				options, selected = p.Options, v
			}
		case "toggle":
			event = "change"
			if _, ok := p.Value.(bool); !ok {
				return viewError(CodeValidation, "Expected boolean value on %s", n.ID)
			}
		case "tabs":
			event = "select"
			options, selected = p.Items, p.Selected
		case "grid":
			if err := validateGridControl(n); err != nil {
				return err
			}
		default:
			return viewError(CodeUnsupported, "Unknown native control %q", n.Type)
		}
		if n.Type != "input" && n.Type != "select" && n.Type != "toggle" && p.Value != nil ||
			n.Type != "select" && len(p.Options) != 0 || n.Type != "tabs" && (len(p.Items) != 0 || p.Selected != "") ||
			n.Type != "grid" && (p.Editable || p.SortColumn != "" || p.SortDirection != "" || p.Filter != "") {
			return viewError(CodeValidation, "Unexpected properties on %s", n.ID)
		}
		if n.Type == "select" || n.Type == "tabs" {
			ids := make(map[string]bool, len(options))
			for _, o := range options {
				if !ValidSurfaceID(o.ID) || ids[o.ID] || strings.TrimSpace(o.Title) == "" {
					return viewError(CodeValidation, "Invalid or duplicate choice on %s", n.ID)
				}
				ids[o.ID] = true
			}
			if !ids[selected] {
				return viewError(CodeValidation, "Unknown selection on %s", n.ID)
			}
		}
		if n.Type != "grid" && len(n.Events) > 0 && (event == "" || len(n.Events) != 1 || n.Events[0] != event) {
			return viewError(CodeValidation, "Invalid events on %s", n.ID)
		}
		if len(n.Children) != 0 && n.Type != "row" && n.Type != "column" {
			return viewError(CodeValidation, "Leaf %s has children", n.ID)
		}
		for i := range n.Children {
			if err := visit(&n.Children[i], depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(view.Root, 1); err != nil {
		return err
	}
	b, err := json.Marshal(view)
	if err != nil {
		return viewError(CodeValidation, "Invalid native view encoding")
	}
	if len(b) > MaxViewBytes {
		return viewError(CodeLimit, "Native view exceeds 1 MiB")
	}
	return nil
}

// ValidateEvent accepts only a declared interaction on the current view.
// Session identity and revision are checked separately by the caller.
func ValidateEvent(root *Node, event EventRequest, readOnly bool) error {
	if readOnly && event.Type != "select" && !gridViewEvent(event.Type) {
		return viewError(CodeForbidden, "Read-only editor")
	}
	limit := MaxViewBytes
	if event.Type == "grid.edit" {
		limit = MaxGridPageBytes
	}
	if len(event.Payload) > limit {
		return viewError(CodeLimit, "Control payload too large")
	}
	empty := len(event.Payload) == 0 || bytes.Equal(bytes.TrimSpace(event.Payload), []byte("{}"))
	if event.Type == "undo" || event.Type == "redo" {
		if event.NodeID == "" && empty {
			return nil
		}
		return viewError(CodeValidation, "Invalid history operation")
	}
	if root != nil && root.Type == "webview" {
		if event.NodeID != root.ID || event.Type != "message" || !slices.Contains(root.Events, "message") {
			return viewError(CodeForbidden, "Undeclared page interaction")
		}
		if !validJSONObject(event.Payload, MaxWebMessageBytes) {
			return viewError(CodeValidation, "Invalid page message")
		}
		return nil
	}
	n := findControl(root, event.NodeID)
	if n == nil || !slices.Contains(n.Events, event.Type) {
		return viewError(CodeForbidden, "Undeclared or disabled control event")
	}
	if n.Type == "grid" {
		return validateGridEvent(n, event)
	}
	if n.Type == "button" && event.Type == "activate" && empty {
		return nil
	}
	key := "value"
	if n.Type == "tabs" {
		key = "id"
	}
	value, valid := eventValue(event.Payload, key)
	if valid {
		switch v := value.(type) {
		case bool:
			if n.Type == "toggle" && event.Type == "change" {
				return nil
			}
		case string:
			if n.Type == "input" && event.Type == "change" {
				return nil
			}
			items := n.Props.Options
			if n.Type == "tabs" {
				items = n.Props.Items
			}
			if slices.ContainsFunc(items, func(o Option) bool { return o.ID == v }) {
				return nil
			}
		}
	}
	return viewError(CodeValidation, "Invalid %s payload for %s", event.Type, n.ID)
}

func findControl(n *Node, id string) *Node {
	if n == nil || n.Props.Disabled || n.Props.ReadOnly && n.Type != "grid" {
		return nil
	}
	if n.ID == id {
		return n
	}
	for i := range n.Children {
		if v := findControl(&n.Children[i], id); v != nil {
			return v
		}
	}
	return nil
}

// Decode exactly one scalar member, rejecting duplicate keys as well as
// additional members. Keep Go 1.24 compatibility for the standalone SDK.
func eventValue(payload []byte, key string) (any, bool) {
	d := json.NewDecoder(bytes.NewReader(payload))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	if tok, err := d.Token(); err != nil || tok != key {
		return nil, false
	}
	value, err := d.Token()
	if err != nil {
		return nil, false
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	_, err = d.Token()
	return value, err == io.EOF
}
