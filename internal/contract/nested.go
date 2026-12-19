package contract

import (
	"regexp"
	"slices"
	"strings"
)

var localRef = regexp.MustCompile("^#/components/schemas/[A-Za-z][A-Za-z0-9_-]{0,63}$")

// Count expanded nodes, including repeated references, before allocating children.
type resolver struct {
	files map[string]map[string]Shape
	base  string
	left  int
}

func (r *resolver) expand(v Shape, depth int) (Shape, error) {
	r.left--
	if depth > 12 || r.left < 0 {
		return Shape{}, bad
	}
	if v.Ref != "" {
		if v.combined() || !reference(v.Ref) || v.Type != "" || v.Properties != nil || v.Items != nil || v.Required != nil || v.Description != "" {
			return Shape{}, bad
		}
		base, fragment, _ := strings.Cut(v.Ref, "#")
		if base != "" {
			prev := r.base
			r.base = base
			defer func() { r.base = prev }()
		}
		model, ok := r.files[r.base][strings.TrimPrefix(fragment, "/components/schemas/")]
		if !ok {
			return Shape{}, bad
		}
		return r.expand(model, depth+1)
	}
	v.Description = ""
	if v.combined() {
		return r.combine(v, depth)
	}
	if v.Properties != nil {
		props := make(map[string]Shape)
		for k, p := range v.Properties {
			child, e := r.expand(p, depth+1)
			if e != nil {
				return Shape{}, bad
			}
			props[k] = child
		}
		v.Properties = props
	}
	if v.Items != nil {
		item, e := r.expand(*v.Items, depth+1)
		if e != nil {
			return Shape{}, bad
		}
		v.Items = &item
	}
	return v, nil
}
func tree(v Shape) *Shape {
	if scalar(v.Type) {
		return nil
	}
	return &v
}
func fieldType(t string, node *Shape) bool {
	if node == nil {
		return scalar(t)
	}
	return !scalar(t) && node.Type == t && node.valid(1, false)
}
func (v Shape) valid(depth int, output bool) bool {
	if depth > 8 || v.Ref != "" || v.Description != "" {
		return false
	}
	if v.combined() || v.Type == "choice" {
		if v.Type != "choice" || v.AllOf != nil || v.Properties != nil || v.Items != nil || v.Required != nil || (v.OneOf == nil) == (v.AnyOf == nil) {
			return false
		}
		branches, _ := v.branches()
		if len(branches) < 2 || len(branches) > 8 {
			return false
		}
		for _, b := range branches {
			if !b.valid(depth+1, output) {
				return false
			}
		}
		return true
	}
	switch v.Type {
	case "array":
		return v.Items != nil && v.Properties == nil && v.Required == nil && v.Items.valid(depth+1, output)
	case "object":
		if v.Items != nil || len(v.Properties) == 0 || len(v.Properties) > 32 {
			return false
		}
		seen := map[string]bool{}
		for _, k := range v.Required {
			if _, ok := v.Properties[k]; !ok || seen[k] {
				return false
			}
			seen[k] = true
		}
		for k, p := range v.Properties {
			if !safe(k) && !(output && (k == "subject" || k == "project" || k == "requestId" || k == "receiptId")) || !p.valid(depth+1, output) {
				return false
			}
		}
		return true
	default:
		return flat(v)
	}
}

// Only unwrap an unambiguous chain ending in an owned object or a row array.
func recordRoot(v Shape) (string, Shape) {
	current := v
	path := []string{}
	for current.Type == "object" {
		if _, ok := current.Properties["subject"]; ok {
			return strings.Join(path, "."), current
		}
		key := ""
		for k, p := range current.Properties {
			if !scalar(p.Type) {
				if key != "" {
					return "", v
				}
				key = k
			}
		}
		if key == "" {
			return "", v
		}
		path = append(path, key)
		current = current.Properties[key]
	}
	if current.Type == "choice" || current.Type == "array" && (current.Items.Type == "object" || current.Items.Type == "choice") {
		return strings.Join(path, "."), current
	}
	return "", v
}
func describe(t string, node *Shape) object {
	if node == nil || scalar(t) {
		return property(t)
	}
	if t == "choice" {
		choices, kind := node.branches()
		list := []object{}
		for _, option := range choices {
			list = append(list, describe(option.Type, &option))
		}
		return object{kind: list}
	}
	if t == "array" {
		return object{"type": "array", "maxItems": 100, "items": describe(node.Items.Type, node.Items)}
	}
	fields := object{}
	for k, p := range node.Properties {
		fields[k] = describe(p.Type, &p)
	}
	return schema(fields, append([]string{}, node.Required...))
}

// Strict mode rejects undeclared input/worker fields. Projection mode copies
// only selected output leaves, including within arrays of objects.
func filter(t string, node *Shape, v any, strict bool) (any, bool) {
	if node == nil || scalar(t) {
		return v, value(t, v)
	}
	if t == "choice" {
		return node.match(v, strict)
	}
	if t == "array" {
		list, ok := v.([]any)
		if !ok || len(list) > 100 {
			return nil, false
		}
		out := make([]any, len(list))
		for i, item := range list {
			clean, ok := filter(node.Items.Type, node.Items, item, strict)
			if !ok {
				return nil, false
			}
			out[i] = clean
		}
		return out, true
	}
	obj, ok := v.(object)
	if !ok {
		return nil, false
	}
	out := object{}
	for k, p := range node.Properties {
		child, exists := obj[k]
		if !exists {
			if slices.Contains(node.Required, k) {
				return nil, false
			}
			continue
		}
		clean, ok := filter(p.Type, &p, child, strict)
		if !ok {
			return nil, false
		}
		out[k] = clean
	}
	return out, !strict || len(obj) == len(out)
}
