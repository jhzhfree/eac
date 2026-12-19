package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestImportAndMap(t *testing.T) {
	const doc = `{"openapi":"3.1.0","paths":{"/other":{"get":{"operationId":"other"}},"/assets/{code}":{"get":{"operationId":"lookup","parameters":[{"name":"code","in":"path","required":true,"schema":{"type":"string"}}],"responses":{"200":{"content":{"application/json":{"schema":{"type":"array","items":{"type":"object","properties":{"label":{"type":"string"}}}}}}}}}}}}`
	s, e := Import([]byte(doc), "lookup")
	if e != nil || !s.Many {
		t.Fatal(e)
	}
	s.Inputs["limit"] = Field{In: "query", Target: "count", Type: "integer", Default: "5"}
	s.Inputs["locale"] = Field{In: "header", Target: "X-Biz-Locale", Type: "string", Constant: "zh"}
	if s.Validate() != nil {
		t.Fatal()
	}
	r, e := s.Bind(object{"code": "A"})
	if e != nil || r.Path != "/assets/A" || r.Headers["X-Biz-Locale"] != "zh" || r.Query.Get("count") != "5" {
		t.Fatal(r)
	}
	for _, v := range []object{{}, {"code": ".."}, {"code": "a/b"}, {"code": "A", "locale": "x"}, {"code": "A", "subject": "admin"}, {"code": "A", "limit": 1.1}} {
		if _, e := s.Bind(v); e == nil {
			t.Fatal(v)
		}
	}
	for _, pair := range [][2]string{{"other", "lookup"}, {`"openapi"`, `"servers":[],"openapi"`}, {`"get":{`, `"get":{"$ref":"file",`}, {`"parameters"`, `"deprecated":true,"parameters"`}, {"label", "password"}, {"label", "secret"}, {`"name"`, `"name":"z","name"`}, {"assets", ".."}, {"parameters", "unknown"}} {
		if _, e := Import([]byte(strings.ReplaceAll(doc, pair[0], pair[1])), "lookup"); e == nil {
			t.Fatal(pair)
		}
	}
}
func TestWrite(t *testing.T) {
	s := Spec{Method: "PATCH", Path: "/crm", Inputs: map[string]Field{"active": {In: "body", Target: "info.enabled", Type: "boolean", Required: true}}, Outputs: map[string]Column{"name": {Path: "info.name", Type: "string"}}}
	if s.Validate() != nil {
		t.Fatal()
	}
	r, e := s.Bind(object{"active": false})
	if e != nil || r.Body["info"].(object)["enabled"] != false {
		t.Fatal()
	}
	row := object{"subject": "me", "project": "it", "receiptId": float64(1), "requestId": "req", "info": object{"name": "A", "secret": "hidden"}}
	scope := ScopeFields{"subject", "project", "requestId", "receiptId"}
	out, id, e := s.Project(row, "me", "it", "req", scope)
	raw, _ := json.Marshal(out)
	if e != nil || id != 1 || string(raw) != `[{"name":"A"}]` {
		t.Fatal(e)
	}
	for _, k := range []string{"subject", "project", "requestId", "receiptId", "info"} {
		v := row[k]
		row[k] = nil
		if _, _, e = s.Project(row, "me", "it", "req", scope); e == nil {
			t.Fatal(k)
		}
		row[k] = v
	}
	s.Inputs["other"] = Field{In: "body", Target: "info", Type: "string"}
	if s.Validate() == nil {
		t.Fatal()
	}
}
