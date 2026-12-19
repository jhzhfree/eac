package contract

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Only sibling documents explicitly supplied in this import can be resolved.
// Names are opaque map keys. There is no URL client or filesystem fallback.
var sibling = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_-]{0,47}[.](yaml|yml|json)$")

func reference(ref string) bool {
	file, fragment, ok := strings.Cut(ref, "#")
	return ok && (file == "" || sibling.MatchString(file)) && localRef.MatchString("#"+fragment)
}
func yamlValue(n *yaml.Node, depth int) (any, error) {
	if depth > 24 || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
		return nil, bad
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := object{}
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			name := strings.ToLower(k.Value)
			if k.Kind != yaml.ScalarNode || k.Anchor != "" || k.Style&yaml.TaggedStyle != 0 || k.Tag != "!!str" && k.Tag != "!!int" || name == "" || name == "<<" || seen[name] {
				return nil, bad
			}
			seen[name] = true
			v, err := yamlValue(n.Content[i+1], depth+1)
			if err != nil {
				return nil, bad
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		list := make([]any, 0, len(n.Content))
		for _, child := range n.Content {
			v, err := yamlValue(child, depth+1)
			if err != nil {
				return nil, bad
			}
			list = append(list, v)
		}
		return list, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
			return n.Value, nil
		case "!!bool", "!!int", "!!float":
			var v any
			if json.Unmarshal([]byte(n.Value), &v) == nil {
				return v, nil
			}
		}
	}
	return nil, bad
}

func document(raw []byte) ([]byte, error) {
	if len(raw) > 30000 || len(bytes.TrimSpace(raw)) == 0 {
		return nil, bad
	}
	if !json.Valid(raw) {
		d := yaml.NewDecoder(bytes.NewReader(raw))
		var n yaml.Node
		if d.Decode(&n) != nil || len(n.Content) != 1 || d.Decode(new(yaml.Node)) != io.EOF {
			return nil, bad
		}
		v, e := yamlValue(n.Content[0], 0)
		if e != nil {
			return nil, bad
		}
		raw, e = json.Marshal(v)
		if e != nil {
			return nil, bad
		}
	}
	if len(raw) > 60000 || !Unique(raw, true) {
		return nil, bad
	}
	return raw, nil
}

// Operations lists IDs for selection only. Import validation is still mandatory.
func Operations(raw []byte) ([]string, error) {
	data, e := document(raw)
	var doc struct {
		OpenAPI string
		Paths   map[string]map[string]struct{ OperationID string }
	}
	if e != nil || json.Unmarshal(data, &doc) != nil || !version.MatchString(doc.OpenAPI) {
		return nil, bad
	}
	var ids []string
	seen := map[string]bool{}
	for _, methods := range doc.Paths {
		for _, op := range methods {
			id := op.OperationID
			if !segment.MatchString(id) || len(id) > 64 || seen[id] {
				return nil, bad
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, bad
	}
	sort.Strings(ids)
	return ids, nil
}

func (r *resolver) load(files map[string]string) error {
	if len(files) > 8 {
		return bad
	}
	left := 90000
	for name, raw := range files {
		left -= len(raw)
		if left < 0 || !sibling.MatchString(name) {
			return bad
		}
		data, e := document([]byte(raw))
		if e != nil {
			return bad
		}
		var file struct {
			Components struct{ Schemas map[string]Shape }
		}
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(&file) != nil || len(file.Components.Schemas) == 0 {
			return bad
		}
		r.files[name] = file.Components.Schemas
	}
	return nil
}

// SiblingName checks a bounded external model name.
func SiblingName(name string) bool { return sibling.MatchString(name) }
