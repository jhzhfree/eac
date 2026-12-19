package pilot

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestBusinessSandbox(t *testing.T) {
	ctx := t.Context()
	a := App{DB: isolatedDB(t), Backend: &Backend{Zone: "local", Environment: "test", Writes: true}, Users: map[string]string{"other": "author@hr"}}
	secret := iam.ID()
	if e := a.RegisterREST(assetProfile, `{"assetKey":"`+secret+`"}`); e != nil {
		t.Fatal(e)
	}
	doc, e := os.ReadFile("../../examples/assets/openapi.json")
	if e != nil {
		t.Fatal(e)
	}
	m, e := parseDocument(importRequest{Dynamic: true, OperationID: "enable", Service: "inventory", System: "assets", Document: doc})
	if e != nil {
		t.Fatal(e)
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	x := System{Code: "assets", Zone: "local", Environment: "test"}
	s.Systems[x.Code] = x
	id := a.revision(m, x)
	if id == "" {
		t.Fatal("empty revision")
	}
	s.Releases[id] = Release{ID: id, Manifest: m, Status: "pending", Author: "author"}
	if _, e = a.DB.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	a.rest["assets"].backend.client = nil // a real transport attempt must fail this test
	a.Operators = map[string]Actor{"writer": {"author", "author"}, "audit": {"auditor", "auditor"}, "local": {"other", "author"}}
	h := a.Handler(t.TempDir())
	run := func(token, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest("POST", "/admin/v1/sandbox", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		text := w.Body.String()
		if w.Code != want || strings.Contains(text, secret) || strings.Contains(text, "hidden") {
			t.Fatal("response", w.Code, want)
		}
		return text
	}
	body := `{"Profile":"sandbox","Revision":"` + id + `","Input":{"key":"mock","code":"A","enabled":true},"Response":{"subject":"test-instance","project":"sandbox","label":"fan","receiptId":99,"requestId":"sandbox-request","extra":"hidden"}}`
	out := run("writer", body, 200)
	for _, fragment := range []string{`"outbound":false`, `"simulatedReceiptId":99`, `"Path":"/assets/A"`, `"records":[{"label":"fan"}]`} {
		if !strings.Contains(out, fragment) {
			t.Fatal(fragment, out)
		}
	}
	run("local", body, 403)
	run("audit", body, 403)
	for _, bad := range []string{strings.Replace(body, "sandbox-request", "wrong", 1), strings.Replace(body, "test-instance", "other", 1), strings.Replace(body, "true", "1", 1), strings.Replace(body, "sandbox", "production", 1), `{"url":"https://other",` + body[1:], `{"Input":{},` + body[1:]} {
		run("writer", bad, 400)
	}
	var calls, events int
	if a.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM calls),count(*) FROM events WHERE action='sandbox' AND target=$1 AND detail->>'outbound'='false' AND detail::text NOT LIKE '%fan%'`, id).Scan(&calls, &events) != nil || calls != 0 || events != 1 {
		t.Fatal("side effects", calls, events)
	}
}
