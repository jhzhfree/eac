package contract

import (
	"reflect"
	"slices"
)

func (v Shape) combined() bool { return v.AllOf != nil || v.OneOf != nil || v.AnyOf != nil }
func (v Shape) branches() ([]Shape, string) {
	if v.OneOf != nil {
		return v.OneOf, "oneOf"
	}
	return v.AnyOf, "anyOf"
}
func (r *resolver) combine(v Shape, depth int) (Shape, error) {
	if v.Properties != nil || v.Required != nil || v.Items != nil || v.OneOf != nil && v.AnyOf != nil {
		return Shape{}, bad
	}
	if v.AllOf != nil {
		if v.Type != "" && v.Type != "object" || v.OneOf != nil || v.AnyOf != nil || len(v.AllOf) < 1 || len(v.AllOf) > 8 {
			return Shape{}, bad
		}
		merged := Shape{Type: "object", Properties: map[string]Shape{}}
		for _, part := range v.AllOf {
			child, err := r.expand(part, depth+1)
			if err != nil || child.Type != "object" || !child.valid(0, true) {
				return Shape{}, bad
			}
			for name, prop := range child.Properties {
				if old, exists := merged.Properties[name]; exists && !reflect.DeepEqual(old, prop) {
					return Shape{}, bad
				}
				merged.Properties[name] = prop
			}
			for _, key := range child.Required {
				if !slices.Contains(merged.Required, key) {
					merged.Required = append(merged.Required, key)
				}
			}
		}
		slices.Sort(merged.Required)
		return merged, nil
	}
	branches, _ := v.branches()
	if len(branches) < 2 || len(branches) > 8 {
		return Shape{}, bad
	}
	options := make([]Shape, 0, len(branches))
	for _, part := range branches {
		child, err := r.expand(part, depth+1)
		if err != nil || v.Type != "" && v.Type != child.Type {
			return Shape{}, bad
		}
		options = append(options, child)
	}
	if v.OneOf != nil {
		return Shape{Type: "choice", OneOf: options}, nil
	}
	return Shape{Type: "choice", AnyOf: options}, nil
}

// Multiple anyOf matches must yield the same projection. Never choose the
// broadest branch or forward the upstream object unchanged.
func (v Shape) match(raw any, strict bool) (any, bool) {
	choices, kind := v.branches()
	var result any
	found := false
	for _, choice := range choices {
		value, ok := filter(choice.Type, &choice, raw, strict)
		if !ok {
			continue
		}
		if found && (kind == "oneOf" || !reflect.DeepEqual(result, value)) {
			return nil, false
		}
		result, found = value, true
	}
	return result, found
}

func (v Shape) objectChoices() bool {
	branches, _ := v.branches()
	for _, option := range branches {
		if option.Type != "object" {
			return false
		}
	}
	return len(branches) > 0
}
func (v Shape) stripOwnership() bool {
	if !v.objectChoices() {
		return false
	}
	choices, _ := v.branches()
	for i := range choices {
		b := &choices[i]
		for _, k := range []string{"subject", "project", "requestId", "receiptId"} {
			if field, ok := b.Properties[k]; ok {
				if k == "receiptId" && field.Type != "integer" || k != "receiptId" && field.Type != "string" {
					return false
				}
				delete(b.Properties, k)
				b.Required = slices.DeleteFunc(slices.Clone(b.Required), func(s string) bool { return s == k })
			}
		}
	}
	return true
}
