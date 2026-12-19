package contract

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCombinedBundle(t *testing.T) {
	main, e := os.ReadFile("../../examples/assets/combined.yaml")
	if e != nil {
		t.Fatal(e)
	}
	models, e := os.ReadFile("../../examples/assets/models.yaml")
	if e != nil {
		t.Fatal(e)
	}
	files := map[string]string{"models.yaml": string(models)}
	ids, e := Operations(main)
	if e != nil || len(ids) != 1 || ids[0] != "maintain" {
		t.Fatal(e)
	}
	s, e := ImportBundle(main, "maintain", files)
	if e != nil {
		t.Fatal(e)
	}
	schema, _ := json.Marshal(s.InputSchema())
	if !strings.Contains(string(schema), "oneOf") || !strings.Contains(string(schema), "anyOf") || strings.Contains(string(schema), "$ref") {
		t.Fatal(string(schema))
	}
	for i, body := range []object{{"reason": "ok"}, {"reason": float64(1)}, {"enabled": true, "parts": []any{}}, {"enabled": true}, {"reason": true}, {"reason": float64(1), "extra": false}} {
		req, e := s.Bind(object{"code": "A", "payload": body})
		if (e == nil) != (i < 3) || e == nil && len(req.Body) != len(body) {
			t.Fatal(i, e)
		}
	}
	for _, v := range []string{"https://example.com/models.yaml", "../models.yaml", "/models.yaml", "other.yaml", "file:///etc/models.yaml", "models.yaml?x"} {
		if _, err := ImportBundle([]byte(strings.ReplaceAll(string(main), "models.yaml", v)), "maintain", files); err == nil {
			t.Fatal(v)
		}
	}
	for _, raw := range []string{string(main) + "---\nfoo: true", strings.Replace(string(main), "3.1.0", "&v 3.1.0", 1), strings.Replace(string(main), "paths:", "paths: {}\npaths:", 1), strings.Replace(string(main), "paths:", "servers: []\npaths:", 1)} {
		if _, e := ImportBundle([]byte(raw), "maintain", files); e == nil {
			t.Fatal("unsafe YAML")
		}
	}
	for _, badModel := range []string{strings.ReplaceAll(string(models), "#/components/schemas/Base", "#/components/schemas/Change"), strings.ReplaceAll(string(models), "parts:", "enabled:"), strings.ReplaceAll(string(models), "quantity", "password")} {
		if _, err := ImportBundle(main, "maintain", map[string]string{"models.yaml": badModel}); err == nil {
			t.Fatal("invalid model")
		}
	}
}
func TestChoiceProjection(t *testing.T) {
	const raw = `{"openapi":"3.0.3","paths":{"/v":{"get":{"operationId":"read","responses":{"200":{"content":{"application/json":{"schema":{"oneOf":[{"type":"object","required":["label"],"properties":{"label":{"type":"string"}}},{"type":"object","required":["count"],"properties":{"count":{"type":"integer"}}}]}}}}}}}}}`
	s, e := Import([]byte(raw), "read")
	if e != nil {
		t.Fatal(e)
	}
	scope := ScopeFields{Subject: "subject", Project: "project"}
	row := object{"label": "name", "subject": "x", "project": "y", "hidden": "no"}
	out, _, err := s.Project(row, "x", "y", "", scope)
	if err != nil || !s.ValidRecords(out) || len(out[0]["result"].(object)) != 1 {
		t.Fatal("projection")
	}
	row["count"] = float64(2)
	if _, _, err := s.Project(row, "x", "y", "", scope); err == nil {
		t.Fatal("ambiguous oneOf")
	}
}
