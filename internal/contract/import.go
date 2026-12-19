package contract

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
)

// Shape describes a bounded JSON subtree. References are resolved at import only.
type Shape struct {
	AllOf       []Shape          `json:"allOf,omitempty"`
	OneOf       []Shape          `json:"oneOf,omitempty"`
	AnyOf       []Shape          `json:"anyOf,omitempty"`
	Type        string           `json:"type"`
	Description string           `json:"description,omitempty"`
	Properties  map[string]Shape `json:"properties,omitempty"`
	Required    []string         `json:"required,omitempty"`
	Items       *Shape           `json:"items,omitempty"`
	Ref         string           `json:"$ref,omitempty"`
}
type content struct {
	Description string
	Required    bool
	Content     map[string]struct{ Schema Shape }
}
type operation struct {
	OperationID, Description, Summary string
	Tags                              []string
	Deprecated                        bool
	Parameters                        []struct {
		Name, In, Description string
		Required              bool
		Schema                Shape
	}
	RequestBody *content
	Responses   map[string]content
}

var version = regexp.MustCompile("^3[.][01][.][0-9]+$")

// Unique checks object keys before decoding into Go maps. Import mode also
// rejects URL and filesystem references, examples and authority-bearing metadata even in unused paths.
func Unique(data []byte, importing bool) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	var walk func(int) bool
	walk = func(depth int) bool {
		if depth > 24 {
			return false
		}
		t, e := d.Token()
		if e != nil {
			return false
		}
		if t == json.Delim('{') || t == json.Delim('[') {
			keys := map[string]bool{}
			for d.More() {
				if t == json.Delim('{') {
					key, e := d.Token()
					k, ok := key.(string)
					if !ok || e != nil {
						return false
					}
					n := strings.ToLower(k)
					if keys[n] {
						return false
					}
					keys[n] = true
					if importing {
						if k == "$ref" {
							ref, err := d.Token()
							path, ok := ref.(string)
							if err != nil || !ok || !reference(path) {
								return false
							}
							continue
						}
						if strings.HasPrefix(n, "$") || strings.HasPrefix(n, "x-") || private.MatchString(k) && n != "subject" && n != "project" && n != "requestid" && n != "receiptid" {
							return false
						}
						switch n {
						case "default", "example", "examples", "servers", "security", "securityschemes", "callbacks", "links", "webhooks":
							return false
						}
					}
				}
				if !walk(depth + 1) {
					return false
				}
			}
			_, e = d.Token()
			return e == nil
		}
		if s, ok := t.(string); ok && importing && (len(s) > 512 || strings.Contains(strings.ToLower(s), "bearer ")) {
			return false
		}
		return true
	}
	return walk(0) && d.Decode(new(any)) == io.EOF
}
func flat(v Shape) bool {
	return !v.combined() && v.Ref == "" && scalar(v.Type) && v.Items == nil && v.Properties == nil && v.Required == nil
}

// Import selects exactly one operation. Neither URLs nor credentials
// are ever copied from the document.
func Import(data []byte, id string) (*Spec, error) { return ImportBundle(data, id, nil) }

// ImportBundle validates an operation against a finite set of uploaded model files.
func ImportBundle(data []byte, id string, files map[string]string) (*Spec, error) {
	data, e := document(data)
	if e != nil {
		return nil, bad
	}
	var doc struct {
		OpenAPI    string
		Info       json.RawMessage
		Components struct{ Schemas map[string]Shape }
		Paths      map[string]map[string]json.RawMessage
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if id == "" || d.Decode(&doc) != nil || !version.MatchString(doc.OpenAPI) {
		return nil, bad
	}
	res := resolver{files: map[string]map[string]Shape{"": doc.Components.Schemas}, left: 128}
	if res.load(files) != nil {
		return nil, bad
	}
	ids := map[string]bool{}
	var chosen *Spec
	for path, methods := range doc.Paths {
		for method, raw := range methods {
			var head struct{ OperationID string }
			if json.Unmarshal(raw, &head) != nil || head.OperationID == "" || ids[head.OperationID] {
				return nil, bad
			}
			ids[head.OperationID] = true
			if head.OperationID != id {
				continue
			}
			var op operation
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if dec.Decode(&op) != nil || op.Deprecated || method != strings.ToLower(method) {
				return nil, bad
			}
			s := &Spec{Method: strings.ToUpper(method), Path: path, Inputs: map[string]Field{}, Outputs: map[string]Column{}}
			for _, p := range op.Parameters {
				model, err := res.expand(p.Schema, 0)
				if err != nil || !flat(model) || p.In == "body" || s.Inputs[p.Name].Type != "" {
					return nil, bad
				}
				s.Inputs[p.Name] = Field{In: p.In, Target: p.Name, Type: model.Type, Required: p.Required}
			}
			if body := op.RequestBody; body != nil {
				v, err := res.expand(body.Content["application/json"].Schema, 0)
				if err != nil || len(body.Content) != 1 || v.Type != "object" && v.Type != "choice" || !v.valid(0, false) || !body.Required && len(v.Required) > 0 {
					return nil, bad
				}
				if v.Type == "choice" {
					if s.Inputs["payload"].Type != "" || !v.objectChoices() {
						return nil, bad
					}
					s.Inputs["payload"] = Field{In: "body", Target: "$", Type: "choice", Schema: &v, Required: body.Required}
				}
				required := map[string]bool{}
				for _, k := range v.Required {
					required[k] = true
				}
				for k, p := range v.Properties {
					if s.Inputs[k].Type != "" {
						return nil, bad
					}
					s.Inputs[k] = Field{In: "body", Target: k, Type: p.Type, Schema: tree(p), Required: required[k]}
				}
			}
			found := false
			for status, resp := range op.Responses {
				if !strings.HasPrefix(status, "2") {
					continue
				}
				if found || status != "200" && status != "201" || len(resp.Content) != 1 {
					return nil, bad
				}
				found = true
				v, err := res.expand(resp.Content["application/json"].Schema, 0)
				if err != nil || !v.valid(0, true) {
					return nil, bad
				}
				root, v := recordRoot(v)
				s.Root = root
				if v.Type == "array" && v.Items != nil && v.Properties == nil && v.Required == nil {
					s.Many = true
					v = *v.Items
				}
				if v.Type == "choice" {
					if !v.stripOwnership() {
						return nil, bad
					}
					s.Outputs["result"] = Column{Type: "choice", Path: "$", Schema: &v}
					continue
				}
				if v.Type != "object" {
					return nil, bad
				}
				for k, p := range v.Properties {
					switch k {
					case "subject", "project", "requestId":
						if p.Type != "string" {
							return nil, bad
						}
					case "receiptId":
						if p.Type != "integer" {
							return nil, bad
						}
					default:
						s.Outputs[k] = Column{Type: p.Type, Path: k, Schema: tree(p)}
					}
				}
			}
			if !found || s.Validate() != nil {
				return nil, bad
			}
			chosen = s
		}
	}
	if chosen == nil {
		return nil, bad
	}
	return chosen, nil
}
