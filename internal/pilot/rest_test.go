package pilot

import (
	"bytes"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const assetProfile = `{"assets":{"endpoint":"https://assets.example","network":"10.0.0.0/8","account":"inventory","project":"ops","version":"v1","health":"/health","auth":"bearer","secretRef":"assetKey","idempotent":true,"routes":{"GET /assets/{code}":"","PATCH /assets/{code}":"/receipts"}}}`
const assetDoc = `{"openapi":"3.0.3","paths":{"/assets/{code}":{"get":{"operationId":"lookup","parameters":[{"name":"code","in":"path","required":true,"schema":{"type":"string"}}],"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"label":{"type":"string"}}}}}}}}}}}`

func TestRESTBinding(t *testing.T) {
	a := App{Backend: &Backend{Zone: "z", Environment: "test"}}
	vault := `{"assetKey":"` + iam.ID() + `"}`
	for _, pair := range [][2]string{{"https", "http"}, {"/receipts", ""}, {"assetKey", "other"}, {"true", "false"}, {"health\"", "../\""}} {
		if a.RegisterREST(strings.ReplaceAll(assetProfile, pair[0], pair[1]), vault) == nil {
			t.Fatal(pair)
		}
	}
	if a.RegisterREST(assetProfile, vault) != nil {
		t.Fatal()
	}
	m, e := parseDocument(importRequest{Dynamic: true, System: "assets", Service: "inventory", OperationID: "lookup", Document: json.RawMessage(assetDoc)})
	x := System{Code: "assets", Zone: "z", Environment: "test"}
	if e != nil || a.revision(m, x) == "" {
		t.Fatal(e)
	}
	rev := a.revision(m, x)
	a.rest["assets"].Version = "v2"
	if a.revision(m, x) == rev {
		t.Fatal("configuration drift")
	}
	m.Contract.Method = "PATCH"
	if a.revision(m, x) != "" {
		t.Fatal("read escalation")
	}
	m.Operation = "create"
	if a.revision(m, x) != "" {
		t.Fatal("writes disabled")
	}
	m.Contract.Path = "/admin/{code}"
	m.Operation = "list"
	m.Contract.Method = "GET"
	if a.revision(m, x) != "" {
		t.Fatal("unapproved route")
	}
}
func TestRESTLifecycle(t *testing.T) {
	db := isolatedDB(t)
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("isolated redis")
	}
	ctx := t.Context()
	secret := iam.ID()
	var writes atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("wrong credential")
			w.WriteHeader(403)
			return
		}
		if r.URL.Path == "/health" && r.Method == "GET" {
			write(w, 200, M{})
			return
		}
		id := r.Header.Get("X-EAC-Request-Id")
		if r.Header.Get("X-EAC-Subject") != "agent" || r.Header.Get("X-EAC-Project") != "ops" || id == "" {
			t.Error("missing scope")
		}
		row := M{"label": "laptop", "private": "hidden", "subject": "agent", "project": "ops"}
		switch {
		case r.Method == "PATCH" && r.URL.Path == "/assets/A":
			var body M
			if decode(r.Body, &body) != nil || body["enabled"] != true || r.Header.Get("Idempotency-Key") != id {
				t.Error("bad write")
			}
			writes.Add(1)
			w.WriteHeader(503)
			return
		case r.Method == "GET" && r.URL.Path == "/receipts/"+id:
			row["receiptId"] = 42
			row["requestId"] = id
		case r.URL.Path == "/assets/B":
			row["project"] = "elsewhere"
		case r.URL.Path == "/assets/A":
		default:
			t.Error("unexpected target")
			w.WriteHeader(404)
			return
		}
		write(w, 200, row)
	}))
	defer upstream.Close()
	a := App{DB: db, Cache: redis.NewClient(&redis.Options{Addr: cache}), Backend: &Backend{Zone: "local", Environment: "test", Writes: true}}
	defer a.Cache.Close()
	if a.RegisterREST(assetProfile, `{"assetKey":"`+secret+`"}`) != nil {
		t.Fatal()
	}
	profile := a.rest["assets"]
	profile.Endpoint = upstream.URL
	profile.backend.client = upstream.Client()
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	d := Device{Credential: iam.Credential{PublicKey: "enrolled"}}
	key := d.Credential.Rotate(time.Now())
	s.Devices["agent"] = d
	s.Systems["assets"] = System{Code: "assets", Zone: "local", Environment: "test"}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	version := 0
	run := func(role string, c Command) string {
		t.Helper()
		c.Version = version
		c.Reason = "test"
		actor := Actor{role, role}
		if err := a.checkWriteSupport(ctx, actor, c); err != nil {
			t.Fatal(c.Action, err)
		}
		result, err := a.change(ctx, actor, c)
		if err != nil {
			t.Fatal(c.Action, err)
		}
		version++
		return result["id"].(string)
	}
	doc, err := os.ReadFile("../../examples/assets/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	authorKey := iam.ID()
	a.Operators = map[string]Actor{authorKey: {"author", "author"}}
	handler := a.Handler(t.TempDir())
	for _, tool := range []string{"lookup", "enable"} {
		payload, _ := json.Marshal(M{"System": "assets", "Service": "inventory", "OperationID": tool, "Document": string(doc), "Version": version})
		req := httptest.NewRequest("POST", "/admin/v1/imports", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+authorKey)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var result struct{ ID string }
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.ID == "" {
			t.Fatal("import", w.Code)
		}
		rev := result.ID
		version++
		draft, err := a.state(ctx)
		if err != nil || draft.Releases[rev].Status != "pending" || draft.Active["inventory/"+tool] != "" {
			t.Fatal("import auto-published")
		}
		run("reviewer", Command{Action: "approve", ID: rev})
		run("operator", Command{Action: "activate", ID: rev})
		g := run("author", Command{Action: "subscribe", Grant: Grant{Instance: "agent", Release: rev, Account: "inventory", Action: "both", Expires: time.Now().Unix() + 120}})
		run("reviewer", Command{Action: "grant", ID: g})
	}

	call := func(path, body string, want int) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		text := w.Body.String()
		if w.Code != want || strings.Contains(text, secret) || strings.Contains(text, "hidden") || strings.Contains(text, "ticketId") {
			t.Errorf("%s status %d expected %d or disclosure", path, w.Code, want)
		}
		return text
	}
	if !strings.Contains(call("/v1/catalog/inventory", "", 200), "outputSchema") {
		t.Fatal("schema")
	}
	const read = "/v1/call/inventory/lookup"
	if !strings.Contains(call(read, `{"code":"A"}`, 200), "laptop") {
		t.Fatal("projection")
	}
	call(read, `{"code":"B"}`, 502)
	call(read, `{"code":"A","subject":"other"}`, 400)
	if !strings.Contains(call("/mcp/inventory", `{"jsonrpc":"2.0","method":"tools/call","id":1,"params":{"name":"lookup","arguments":{"code":"A"}}}`, 200), "structuredContent") {
		t.Fatal("MCP")
	}
	const update = "/v1/call/inventory/enable"
	const args = `{"code":"A","enabled":true,"key":"one"}`
	var group sync.WaitGroup
	replies := make([]string, 8)
	for i := range replies {
		group.Go(func() { replies[i] = call(update, args, 202) })
	}
	group.Wait()
	var out Result
	for _, reply := range replies {
		var other Result
		if json.Unmarshal([]byte(reply), &other) != nil || other.ID == "" || out.ID != "" && other.ID != out.ID {
			t.Fatal("multiple invocations")
		}
		out = other
	}
	if json.Unmarshal([]byte(call(update, args, 202)), &out) != nil || out.Status != "UNKNOWN" {
		t.Fatal("expected uncertain write")
	}
	call(update, args, 202)
	call(update, strings.Replace(args, "true", "false", 1), 409)
	for _, v := range []string{call("/v1/status/"+out.ID, "", 200), call(update, args, 200)} {
		if !strings.Contains(v, `"receiptId":42`) {
			t.Fatal("receipt")
		}
	}
	if writes.Load() != 1 {
		t.Fatal("duplicate execution")
	}
}
