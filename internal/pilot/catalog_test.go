package pilot

import (
	"encoding/json"
	"testing"
)

func TestImport(t *testing.T) {
	const path = `"paths":{"/tickets":{"post":{"operationId":"apply","responses":{"200":{}}}}}`
	for _, extra := range []string{"", `"x-secret":"bad",`, `"example":"bad",`, `"$ref":"https://example",`, `"items":{},`} {
		m, e := parseDocument(importRequest{System: "it", Service: "svc", OperationID: "apply", Document: json.RawMessage(`{"openapi":"3.0.3",` + extra + path + "}")})
		if extra == "" && (e != nil || m.Operation != "submit") || extra != "" && e == nil {
			t.Fatal(extra)
		}
	}
}
func TestSandboxBoundary(t *testing.T) {
	for _, input := range []string{`{"Operation":"list","Profile":"production"}`, `{"Operation":"list","Profile":"sandbox","url":"http://example"}`} {
		if _, err := sandbox([]byte(input)); err == nil {
			t.Fatal("untrusted target")
		}
	}
}
