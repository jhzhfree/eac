package contract

import "sort"

func property(t string) object {
	p := object{"type": t}
	switch t {
	case "string":
		p["maxLength"] = 512
	case "integer":
		p["minimum"] = -9007199254740991
		p["maximum"] = 9007199254740991
	}
	return p
}
func schema(props object, required []string) object {
	sort.Strings(required)
	return object{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// InputSchema is shared by the catalog and review console.
func (s Spec) InputSchema() object {
	p := object{}
	req := []string{}
	for k, f := range s.Inputs {
		if f.Constant != "" {
			continue
		}
		prop := describe(f.Type, f.Schema)
		if f.Type == "string" && (f.In == "path" || f.In == "header") {
			prop["pattern"] = segment.String()
			prop["maxLength"] = 128
		}
		if f.Default != "" {
			prop["default"], _ = literal(f.Type, f.Default)
		}
		p[k] = prop
		if f.Required {
			req = append(req, k)
		}
	}
	if s.Method != "GET" {
		p["key"] = object{"type": "string", "pattern": "^[A-Za-z0-9_-]{1,64}$"}
		req = append(req, "key")
	}
	return schema(p, req)
}

// OutputSchema describes projected records in the invocation envelope.
func (s Spec) OutputSchema() object {
	p := object{}
	req := []string{}
	for k, c := range s.Outputs {
		p[k] = describe(c.Type, c.Schema)
		req = append(req, k)
	}
	limit := 1
	if s.Many {
		limit = 100
	}
	return schema(object{"invocationId": property("string"), "status": property("string"), "receiptId": property("integer"), "records": object{"type": "array", "items": schema(p, req), "maxItems": limit}}, []string{"invocationId", "status"})
}
