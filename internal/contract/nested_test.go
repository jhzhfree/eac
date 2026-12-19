package contract

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestNestedModels(t *testing.T) {
	raw, err := os.ReadFile("../../examples/assets/nested.json")
	if err != nil {
		t.Fatal(err)
	}
	get, e := Import(raw, "lookup")
	if e != nil || get.Root != "data.rows" || !get.Many {
		t.Fatal(get, e)
	}
	update, e := Import(raw, "enable")
	if e != nil || update.Root != "data" || update.Many {
		t.Fatal(update, e)
	}
	schemaBytes, _ := json.Marshal([]object{update.InputSchema(), get.OutputSchema()})
	if strings.Contains(string(schemaBytes), "$ref") || strings.Count(string(schemaBytes), "maxItems") < 3 {
		t.Fatal("unresolved models")
	}
	line := object{"label": "part", "quantity": float64(1)}
	args := object{"code": "A", "change": object{"enabled": true, "parts": []any{line}}}
	if _, err := update.Bind(args); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []object{{"quantity": float64(1)}, {"label": "A", "quantity": "1"}, {"quantity": float64(1), "label": "A", "subject": "other"}} {
		args["change"].(object)["parts"] = []any{invalid}
		if _, err := update.Bind(args); err == nil {
			t.Fatal("invalid nested field")
		}
	}
	line["extra"] = "hidden"
	row := object{"subject": "agent", "project": "ops", "label": "A", "detail": object{"parts": []any{line}}}
	data := object{"data": object{"rows": []any{row}}}
	result, _, err := get.Project(data, "agent", "ops", "id", ScopeFields{Subject: "subject", Project: "project"})
	if err != nil || !get.ValidRecords(result) {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(result)
	if strings.Contains(string(encoded), "hidden") {
		t.Fatal("projection leak")
	}
	result[0]["detail"].(object)["parts"] = []any{line}
	if get.ValidRecords(result) {
		t.Fatal("unexpected worker field")
	}
	for _, sub := range []string{"https://example.invalid/schema", "file:///schema", "#/components/schemas/Change", "#/components/schemas/Missing"} {
		if _, e := Import([]byte(strings.ReplaceAll(string(raw), "#/components/schemas/Line", sub)), "enable"); e == nil {
			t.Fatal(sub)
		}
	}
}
