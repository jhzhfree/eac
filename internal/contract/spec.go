// Package contract maps reviewed REST operations without executing expressions or resolving URLs.
package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type object = map[string]any

// Spec is the complete non-secret mapping included in the release digest.
type Spec struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Inputs  map[string]Field  `json:"inputs"`
	Outputs map[string]Column `json:"outputs"`
	Root    string            `json:"root,omitempty"`
	Many    bool              `json:"many,omitempty"`
}

// Field maps an input to a path segment, query, business header or JSON property.
type Field struct {
	Schema   *Shape `json:"schema,omitempty"`
	Type     string `json:"type"`
	In       string `json:"in"`
	Target   string `json:"target"`
	Required bool   `json:"required,omitempty"`
	Default  string `json:"default,omitempty"`
	Constant string `json:"constant,omitempty"`
}

// Column selects a projected value from each authorized record.
type Column struct {
	Schema *Shape `json:"schema,omitempty"`
	Type   string `json:"type"`
	Path   string `json:"path"`
}

// Request contains only the relative target and business values.
type Request struct {
	Path    string
	Query   url.Values
	Headers map[string]string
	Body    object
}

var (
	bad     = errors.New("INVALID_CONTRACT")
	name    = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_-]{0,63}$")
	segment = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")
	private = regexp.MustCompile("(?i)(password|authorization|secret|cookie|token|api[-_]?key|^key$|^subject$|^project$|^requester$|^requestId$|^receiptId$|^x-eac-)")
)

func safe(n string) bool { return name.MatchString(n) && !private.MatchString(n) }
func dotted(n string) bool {
	parts := strings.Split(n, ".")
	if len(parts) > 6 {
		return false
	}
	for _, p := range parts {
		if !safe(p) {
			return false
		}
	}
	return true
}
func scalar(t string) bool { return t == "string" || t == "integer" || t == "boolean" }
func value(t string, v any) bool {
	switch x := v.(type) {
	case string:
		return t == "string" && utf8.ValidString(x) && len([]rune(x)) <= 512
	case bool:
		return t == "boolean"
	case float64:
		return t == "integer" && x >= -9007199254740991 && x <= 9007199254740991 && float64(int64(x)) == x
	}
	return false
}
func literal(t, s string) (any, error) {
	if t == "string" && value(t, s) && !strings.Contains(strings.ToLower(s), "bearer ") {
		return s, nil
	}
	var v any
	if t != "string" && json.Unmarshal([]byte(s), &v) == nil && value(t, v) {
		return v, nil
	}
	return nil, bad
}
func wire(v any) string {
	if n, ok := v.(float64); ok {
		return strconv.FormatInt(int64(n), 10)
	}
	return fmt.Sprint(v)
}

// Validate rejects ambiguous targets and unbound or unsafe URL components.
func (s Spec) Validate() error {
	switch s.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return bad
	}
	if !strings.HasPrefix(s.Path, "/") || len(s.Path) > 256 || len(s.Inputs) > 32 || len(s.Outputs) < 1 || len(s.Outputs) > 32 || s.Root != "" && !dotted(s.Root) || s.Many && s.Method != "GET" {
		return bad
	}
	vars := map[string]bool{}
	for _, p := range strings.Split(s.Path[1:], "/") {
		if segment.MatchString(p) {
			continue
		}
		if len(p) < 3 || p[0] != '{' || p[len(p)-1] != '}' {
			return bad
		}
		n := p[1 : len(p)-1]
		if !safe(n) || vars[n] {
			return bad
		}
		vars[n] = true
	}
	seen := map[string]bool{}
	bodyFields := 0
	whole := false
	for n, f := range s.Inputs {
		if f.In == "body" {
			bodyFields++
			if f.Target == "$" {
				if f.Type != "choice" || f.Schema == nil || !f.Schema.objectChoices() {
					return bad
				}
				whole = true
			}
		}
		if !safe(n) || !fieldType(f.Type, f.Schema) || f.Schema != nil && (f.In != "body" || f.Default != "" || f.Constant != "") || f.Target != "$" && !dotted(f.Target) || f.Target == "$" && f.In != "body" || f.In != "body" && strings.Contains(f.Target, ".") {
			return bad
		}
		k := f.In + "." + strings.ToLower(f.Target)
		for other := range seen {
			if k == other || strings.HasPrefix(k, other+".") || strings.HasPrefix(other, k+".") {
				return bad
			}
		}
		seen[k] = true
		switch f.In {
		case "path":
			if !vars[f.Target] || !f.Required {
				return bad
			}
			delete(vars, f.Target)
		case "query":
		case "header":
			if !strings.HasPrefix(f.Target, "X-Biz-") {
				return bad
			}
		case "body":
			if s.Method == "GET" {
				return bad
			}
		default:
			return bad
		}
		if f.Default != "" && (f.Required || f.Constant != "") {
			return bad
		}
		if raw := f.Default + f.Constant; raw != "" {
			v, err := literal(f.Type, raw)
			if err != nil || (f.In == "header" || f.In == "path") && !segment.MatchString(wire(v)) {
				return bad
			}
		}
	}
	if whole && bodyFields != 1 || len(vars) != 0 {
		return bad
	}
	for n, c := range s.Outputs {
		if !safe(n) || !fieldType(c.Type, c.Schema) || !dotted(c.Path) && !(c.Path == "$" && c.Type == "choice" && c.Schema != nil && c.Schema.objectChoices()) {
			return bad
		}
	}
	return nil
}

// Bind validates caller arguments against a previously validated Spec.
func (s Spec) Bind(args object) (Request, error) {
	r := Request{s.Path, url.Values{}, map[string]string{}, object{}}
	for k := range args {
		if f, ok := s.Inputs[k]; !ok || f.Constant != "" {
			return Request{}, bad
		}
	}
	for n, f := range s.Inputs {
		v, ok := args[n]
		if !ok {
			if raw := f.Constant + f.Default; raw != "" {
				v, _ = literal(f.Type, raw)
			} else if f.Required {
				return Request{}, bad
			} else {
				continue
			}
		}
		if _, ok := filter(f.Type, f.Schema, v, true); !ok {
			return Request{}, bad
		}
		text := ""
		if f.In != "body" {
			text = wire(v)
		}
		if (f.In == "header" || f.In == "path") && !segment.MatchString(text) {
			return Request{}, bad
		}
		switch f.In {
		case "path":
			r.Path = strings.ReplaceAll(r.Path, "{"+f.Target+"}", text)
		case "query":
			r.Query.Set(f.Target, text)
		case "header":
			r.Headers[f.Target] = text
		case "body":
			if f.Target == "$" {
				r.Body = v.(object)
				continue
			}
			cur := r.Body
			parts := strings.Split(f.Target, ".")
			for _, p := range parts[:len(parts)-1] {
				if cur[p] == nil {
					cur[p] = object{}
				}
				cur = cur[p].(object)
			}
			cur[parts[len(parts)-1]] = v
		}
	}
	return r, nil
}
func at(v any, path string) any {
	if path != "" {
		for _, k := range strings.Split(path, ".") {
			m, _ := v.(object)
			v = m[k]
		}
	}
	return v
}

// ScopeFields selects deployment-approved ownership and receipt attributes.
type ScopeFields struct {
	Subject   string `json:"subject"`
	Project   string `json:"project"`
	RequestID string `json:"requestId"`
	ReceiptID string `json:"receiptId"`
}

// Valid requires distinct, bounded selectors.
func (f ScopeFields) Valid() bool {
	seen := map[string]bool{}
	for _, path := range []string{f.Subject, f.Project, f.RequestID, f.ReceiptID} {
		if seen[path] || len(path) > 128 {
			return false
		}
		seen[path] = true
		for _, k := range strings.Split(path, ".") {
			if !name.MatchString(k) {
				return false
			}
		}
	}
	return true
}

// Project fails the whole response on a scope or type mismatch, including receipts.
func (s Spec) Project(raw any, who, project, id string, scope ScopeFields) ([]object, int64, error) {
	v := at(raw, s.Root)
	rows := []any{v}
	if s.Many {
		var ok bool
		rows, ok = v.([]any)
		if !ok || len(rows) > 100 {
			return nil, 0, bad
		}
	}
	out := make([]object, 0, len(rows))
	// Keep JSON-RPC structured and escaped text results within the SDK response limit.
	remaining := 20 << 10
	var receipt int64
	for _, row := range rows {
		m, ok := row.(object)
		if !ok || who == "" || project == "" || at(m, scope.Subject) != who || at(m, scope.Project) != project {
			return nil, 0, bad
		}
		if s.Method != "GET" {
			n, ok := at(m, scope.ReceiptID).(float64)
			if !ok || !value("integer", n) || n <= 0 || id == "" || at(m, scope.RequestID) != id {
				return nil, 0, bad
			}
			receipt = int64(n)
		}
		x := object{}
		for k, c := range s.Outputs {
			v := at(row, c.Path)
			if c.Path == "$" {
				v = row
			}
			clean, ok := filter(c.Type, c.Schema, v, false)
			if !ok {
				return nil, 0, bad
			}
			x[k] = clean
		}
		encoded, _ := json.Marshal(x)
		remaining -= len(encoded) + 1
		if remaining < 0 {
			return nil, 0, bad
		}
		out = append(out, x)
	}
	return out, receipt, nil
}

// ValidRecords checks projected Worker data against the published output schema.
func (s Spec) ValidRecords(rows []object) bool {
	if !s.Many && len(rows) != 1 || len(rows) > 100 {
		return false
	}
	for _, row := range rows {
		if len(row) != len(s.Outputs) {
			return false
		}
		for name, c := range s.Outputs {
			if _, ok := filter(c.Type, c.Schema, row[name], true); !ok {
				return false
			}
		}
	}
	return true
}
