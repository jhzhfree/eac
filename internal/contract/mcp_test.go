package contract

import "testing"

func TestMCPModel(t *testing.T) {
	raw, _ := MCPRecord([]byte(`{"type":"object","properties":{"parts":{"type":"array","items":{"type":"integer"}}},"required":["parts"],"additionalProperties":false}`))
	s, e := MCPInput(raw)
	if e != nil || !s.MCPArguments(object{"parts": []any{float64(1)}}) || s.MCPArguments(object{}) || s.MCPArguments(object{"parts": []any{"bad"}}) || s.MCPArguments(object{"parts": []any{}, "extra": true}) {
		t.Fatal("arguments")
	}
	for _, key := range []string{"subject", "token", "key"} {
		if _, e = MCPInput(object{"type": "object", "properties": object{key: object{"type": "string"}}}); e == nil {
			t.Fatal(key)
		}
	}
	raw["$ref"] = "file"
	if _, e = MCPInput(raw); e == nil {
		t.Fatal("unsupported schema")
	}
	p := MCPProjection{Root: "assets", Many: true, Subject: "owner", Project: "site", Outputs: map[string]Column{"label": {Type: "string", Path: "name"}}}
	if !p.Valid() {
		t.Fatal("model")
	}
	item := object{"name": "fan", "owner": "a", "site": "b", "hidden": "x"}
	rows, e := p.ProjectRows(object{"assets": []any{item}}, "a", "b")
	if e != nil || len(rows) != 1 || len(rows[0]) != 1 || rows[0]["label"] != "fan" {
		t.Fatal("projection")
	}
	if _, e = p.ProjectRows(object{"assets": []any{item}}, "a", "other"); e == nil {
		t.Fatal("scope")
	}
}
