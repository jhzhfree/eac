package contract

import (
	"encoding/json"
	"strings"
)

// MCPProjection is deployment policy, never an upstream-selected field list.
type MCPProjection struct {
	Root    string            `json:"root,omitempty"`
	Many    bool              `json:"many,omitempty"`
	Outputs map[string]Column `json:"outputs"`
	Subject string            `json:"subject"`
	Project string            `json:"project"`
}

func (p MCPProjection) spec() Spec {
	return Spec{Method: "GET", Path: "/records", Root: p.Root, Many: p.Many, Outputs: p.Outputs}
}

func (p MCPProjection) Valid() bool {
	if p.spec().Validate() != nil || p.Subject == p.Project {
		return false
	}
	for _, k := range []string{p.Subject, p.Project} {
		if !name.MatchString(k) {
			return false
		}
		for _, c := range p.Outputs {
			if c.Path == "$" || strings.Split(c.Path, ".")[0] == k {
				return false
			}
		}
	}
	return true
}

func (p MCPProjection) ValidRecords(rows []object) bool { return p.spec().ValidRecords(rows) }
func (p MCPProjection) OutputSchema() object            { return p.spec().OutputSchema() }
func (p MCPProjection) ProjectRows(raw any, who, project string) ([]object, error) {
	rows, _, err := p.spec().Project(raw, who, project, "", ScopeFields{Subject: p.Subject, Project: p.Project})
	return rows, err
}

// MCPInput accepts a closed subset. Never silently discard upstream constraints.
func MCPInput(raw any) (*Shape, error) {
	budget := 128
	var parse func(any, int) (Shape, error)
	parse = func(raw any, depth int) (Shape, error) {
		var s Shape
		budget--
		m, ok := raw.(object)
		if !ok || depth > 8 || budget < 0 {
			return s, bad
		}
		s.Type, _ = m["type"].(string)
		for k, v := range m {
			switch k {
			case "description", "title":
				if str, ok := v.(string); !ok || len(str) > 512 {
					return s, bad
				}
			case "type":
			case "properties":
				props, ok := v.(object)
				if !ok || s.Type != "object" || len(props) > 32 {
					return s, bad
				}
				s.Properties = map[string]Shape{}
				for key, child := range props {
					if !safe(key) {
						return s, bad
					}
					x, e := parse(child, depth+1)
					if e != nil {
						return s, e
					}
					s.Properties[key] = x
				}
			case "required":
				names, ok := v.([]any)
				if !ok || s.Type != "object" {
					return s, bad
				}
				for _, key := range names {
					str, ok := key.(string)
					if !ok {
						return s, bad
					}
					s.Required = append(s.Required, str)
				}
			case "items":
				if s.Type != "array" {
					return s, bad
				}
				item, e := parse(v, depth+1)
				if e != nil {
					return s, e
				}
				s.Items = &item
			case "additionalProperties":
				if s.Type != "object" || v != false {
					return s, bad
				}
			default:
				return s, bad
			}
		}
		if depth == 0 && s.Type == "object" && len(s.Properties) == 0 && len(s.Required) == 0 {
			return s, nil
		}
		if !s.valid(depth, false) {
			return s, bad
		}
		return s, nil
	}
	s, e := parse(raw, 0)
	if e != nil || s.Type != "object" {
		return nil, bad
	}
	return &s, nil
}

func (s Shape) MCPArguments(args object) bool {
	if args == nil {
		return false
	}
	_, ok := filter(s.Type, &s, args, true)
	return ok
}
func (s Shape) MCPSchema() object { return describe(s.Type, &s) }

// Decode a structured result or a single JSON text result, never arbitrary prose.
func MCPRecord(data []byte) (object, error) {
	var v object
	if !Unique(data, false) || json.Unmarshal(data, &v) != nil || v == nil {
		return nil, bad
	}
	return v, nil
}

// ProjectResponse requires one correlated receipt for an approved write.
func (p MCPProjection) ProjectResponse(raw any, who, project, id string) ([]object, int64, error) {
	spec := p.spec()
	if id != "" {
		if p.Many {
			return nil, 0, bad
		}
		spec.Method = "POST"
	}
	return spec.Project(raw, who, project, id, ScopeFields{Subject: p.Subject, Project: p.Project, RequestID: "requestId", ReceiptID: "receiptId"})
}

// FederationSchema adds the platform idempotency key outside upstream arguments.
func (s Shape) FederationSchema(write bool) object {
	out := s.MCPSchema()
	if write {
		out["properties"].(object)["key"] = object{"type": "string", "pattern": "^[A-Za-z0-9_-]{1,64}$"}
		out["required"] = append(out["required"].([]string), "key")
	}
	return out
}
