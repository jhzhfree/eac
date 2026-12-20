package pilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
)

func TestBusinessMCP(t *testing.T) {
	t.Run("local", func(t *testing.T) { businessMCP(t, false, false) })
	t.Run("worker", func(t *testing.T) { businessMCP(t, true, false) })
}
func TestFederationApproval(t *testing.T) {
	t.Run("local", func(t *testing.T) { businessMCP(t, false, true) })
	t.Run("worker", func(t *testing.T) { businessMCP(t, true, true) })
}
func businessMCP(t *testing.T, remote, approval bool) {
	db := isolatedDB(t)
	ctx := t.Context()
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("isolated Redis")
	}
	paged := remote && !approval
	secret := iam.ID()
	var calls, requests, queries atomic.Int32
	var drift atomic.Bool
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/mcp" || bearer(r) != secret {
			t.Error("isolation")
			w.WriteHeader(403)
			return
		}
		var msg struct {
			Method string
			Params struct {
				Name      string
				Arguments M
			}
		}
		if json.NewDecoder(r.Body).Decode(&msg) != nil {
			t.Error("rpc")
			return
		}
		result := M{}
		switch msg.Method {
		case "tools/list":
			schema := M{"type": "object", "properties": M{"code": M{"type": "string"}}, "required": []string{"code"}, "additionalProperties": false}
			if paged {
				schema["properties"].(M)["cursor"] = M{"type": "string"}
			}
			result["tools"] = []M{{"name": "lookup", "description": "Find stock", "inputSchema": schema, "annotations": M{"readOnlyHint": !approval != drift.Load(), "idempotentHint": approval}}}
			if approval {
				result["tools"] = append(result["tools"].([]M), M{"name": "receipt", "annotations": M{"readOnlyHint": true}, "inputSchema": M{"type": "object", "properties": M{"requestId": M{"type": "string"}}, "required": []string{"requestId"}}})
			}
		case "tools/call":
			if msg.Params.Name == "receipt" {
				id, _ := msg.Params.Arguments["requestId"].(string)
				if !approval || !valid(id) || len(msg.Params.Arguments) != 1 || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-EAC-Subject") != "agent" {
					t.Error("receipt query scope")
				}
				item := M{"status": "SUCCESS", "subject": "agent", "requestId": id, "project": "ops", "receiptId": 72}
				switch queries.Add(1) {
				case 1:
					item["status"] = "PENDING"
					delete(item, "receiptId")
				case 2:
					item["requestId"] = "wrong"
				}
				result["structuredContent"] = item
				break
			}
			size := 1
			if paged && msg.Params.Arguments["cursor"] == "next" {
				size = 2
			}
			if r.Header.Get("X-EAC-Subject") != "agent" || r.Header.Get("X-EAC-Project") != "ops" || msg.Params.Name != "lookup" || len(msg.Params.Arguments) != size {
				t.Error("scope")
			}
			calls.Add(1)
			item := M{"owner": "agent", "site": "ops", "name": "laptop", "available": 4, "private": "hidden"}
			if msg.Params.Arguments["code"] == "B" {
				item["site"] = "other"
			}
			data := M{"assets": []M{item}}
			if paged && msg.Params.Arguments["code"] == "A" {
				if size == 1 {
					data["nextCursor"] = "next"
				} else {
					item["name"] = "second"
				}
			}
			if approval {
				id := r.Header.Get("Idempotency-Key")
				if !valid(id) || id != r.Header.Get("X-EAC-Request-ID") {
					t.Error("correlation")
				}
				if msg.Params.Arguments["code"] == "lost" || msg.Params.Arguments["code"] == "auto" {
					w.WriteHeader(503)
					return
				}
				item["requestId"], item["receiptId"] = id, 71
				data["assets"] = item
			}
			if msg.Params.Arguments["code"] == "text" {
				raw, _ := json.Marshal(data)
				result["content"] = []M{{"type": "text", "text": string(raw)}}
			} else {
				result["structuredContent"] = data
			}
		default:
			t.Error("unexpected method")
		}
		reply := M{"jsonrpc": "2.0", "id": 1, "result": result}
		if approval && msg.Method == "tools/call" {
			w.Header().Set("Content-Type", "text/event-stream")
			b, _ := json.Marshal(reply)
			w.Write([]byte("data: " + string(b) + "\n\n"))
			return
		}
		write(w, 200, reply)
	}))
	defer upstream.Close()
	a := App{StorageKey: iam.ID(), DB: db, Cache: redis.NewClient(&redis.Options{Addr: cache}), Backend: &Backend{Zone: "local", Environment: "test"}}
	defer a.Cache.Close()
	raw, err := os.ReadFile("../../examples/assets/federation.json")
	if err != nil || a.RegisterSources(string(raw)) == nil {
		t.Fatal("missing credential")
	}
	config := strings.Replace(string(raw), `"stock": {`, `"stock":{"token":"`+secret+`",`, 1)
	if a.RegisterSources(strings.Replace(config, "/mcp", "/mcp/../other", 1)) == nil {
		t.Fatal("unsafe path")
	}
	if approval {
		config = strings.Replace(config, `"many": true`, `"many": false`, 1)
		config = strings.Replace(config, `"stock":{`, `"stock":{"approval":true,"receiptTool":"receipt",`, 1)
		if a.RegisterSources(config) == nil {
			t.Fatal("disabled writes")
		}
		a.Backend.Writes = true
	}
	if paged {
		config = strings.Replace(config, `"stock":{`, `"stock":{"pagination":{"argument":"cursor","next":"nextCursor","maxPages":3},`, 1)
	}
	if a.RegisterSources(config) != nil {
		t.Fatal("config")
	}
	f := a.sources["stock"]
	f.Origin = upstream.URL
	f.client = upstream.Client()
	region := "local"
	if remote {
		region = "branch"
		f.Zone = region
		worker := &App{Backend: &Backend{Zone: region, Environment: "test", Writes: approval}, sources: a.sources}
		public := *f
		public.Token, public.client, public.gateway = "", nil, &a
		a.sources = map[string]*Source{"stock": &public}
		f = &public
		startWorker(t, &a, worker)
	}
	obs, e := f.inspect(ctx)
	if e != nil {
		t.Fatal("inspect", e)
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	d := Device{Credential: iam.Credential{PublicKey: "enrolled"}}
	key := d.Credential.Rotate(time.Now())
	if approval {
		d.RequireProof = true
		d.Owner = "owner"
		pol := Policy{Environment: "test", MaxRisk: "R2"}
		s.PolicyID = digest(pol)
		s.Policies = map[string]PolicyVersion{s.PolicyID: {Rule: pol, Approved: true}}
	}
	s.Devices["agent"] = d
	s.Systems["assets"] = System{Code: "assets", Zone: region, Environment: "test"}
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

	m := Manifest{Operation: "list", System: "assets", Tool: "lookup", Service: "inventory", Source: "stock", Description: "Inventory", Pin: obs["pin"].(string)}
	if approval {
		if _, err := a.change(ctx, Actor{"author", "author"}, Command{Action: "candidate", Manifest: m, Reason: "downgrade"}); err == nil {
			t.Fatal("approval downgrade")
		}
		m.Operation = "submit"
	}
	rev := run("author", Command{Action: "candidate", Manifest: m})
	before := requests.Load()
	in := M{"code": "A"}
	item := M{"owner": "test-instance", "site": "sandbox", "name": "fan", "available": 1, "private": "hidden"}
	response := M{"assets": []M{item}}
	if approval {
		in["key"] = "test"
		item["requestId"], item["receiptId"] = "sandbox-request", 44
		response["assets"] = item
	}
	body, _ := json.Marshal(M{"Profile": "sandbox", "Revision": rev, "Input": in, "Response": response})
	if approval {
		bad := strings.Replace(string(body), "sandbox-request", "wrong", 1)
		if _, err := a.simulate(ctx, Actor{"author", "author"}, []byte(bad)); err == nil {
			t.Fatal("uncorrelated receipt")
		}
	}
	mock, e := a.simulate(ctx, Actor{"author", "author"}, body)
	payload, _ := json.Marshal(mock)
	if e != nil || mock["responseChecked"] != true || requests.Load() != before || strings.Contains(string(payload), "hidden") || !strings.Contains(string(payload), "fan") {
		t.Fatal("MCP sandbox", e)
	}
	run("reviewer", Command{Action: "approve", ID: rev})
	run("operator", Command{Action: "activate", ID: rev})
	grant := run("author", Command{Action: "subscribe", Grant: Grant{Release: rev, Instance: "agent", Account: "warehouse", Action: "both", Expires: time.Now().Unix() + 120}})
	run("reviewer", Command{Action: "grant", ID: grant})
	if approval {
		testMCPDecisions(t, &a, d, grant, &calls)
		return
	}
	handler := a.Handler(t.TempDir())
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
	// A legacy ticket outage must not block an unrelated inventory source.
	if err := a.Cache.Set(ctx, "failures", 5, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	defer a.Cache.Del(ctx, "failures")
	if err := a.Cache.Set(ctx, "failures:mcp:stock", 5, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	defer a.Cache.Del(ctx, "failures:mcp:stock")
	call(read, `{"code":"A"}`, 503)
	a.Cache.Del(ctx, "failures:mcp:stock")
	extra := int32(0)
	if paged {
		extra = 1
		call(read, `{"code":"A","cursor":"forged"}`, 400)
	}
	text := call(read, `{"code":"A"}`, 200)
	if !strings.Contains(text, "laptop") || paged && !strings.Contains(text, "second") || strings.Contains(text, "nextCursor") {
		t.Fatal("projection")
	}

	call(read, `{"code":"A","project":"other"}`, 400)
	call(read, `{"code":1}`, 400)
	if !strings.Contains(call("/mcp/inventory", `{"jsonrpc":"2.0","method":"tools/call","id":1,"params":{"name":"lookup","arguments":{"code":"text"}}}`, 200), "structuredContent") {
		t.Fatal("MCP")
	}
	if calls.Load() != 2+extra {
		t.Fatal("unvalidated call")
	}
	call(read, `{"code":"B"}`, 403)
	call(read, `{"code":"A"}`, 403)
	if calls.Load() != 3+extra {
		t.Fatal("quarantine")
	}
	drift.Store(true)
	if _, err = f.inspect(ctx); err != denied {
		t.Fatal("write drift")
	}
}

func testMCPDecisions(t *testing.T, a *App, d Device, grant string, calls *atomic.Int32) {
	ctx := t.Context()
	p := Identity{ID: "agent", Until: time.Now().Unix() + 120, Stamp: digest(d)}
	const tool = "inventory/lookup"
	s, err := a.state(ctx)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := json.Marshal(a.catalog(s, p, "inventory", nil))
	if !strings.Contains(string(schema), `"key"`) || !strings.Contains(string(schema), `"readOnlyHint":false`) {
		t.Fatal("R2 schema")
	}
	if _, err := a.call(ctx, p, tool, Input{args: M{"code": "A"}}); err == nil {
		t.Fatal("missing key")
	}
	for _, tc := range []struct {
		code, status string
		count        int32
	}{{"reject", "REJECTED", 0}, {"ok", "SUCCESS", 1}, {"lost", "UNKNOWN", 2}, {"auto", "UNKNOWN", 3}, {"revoke", "DENIED", 3}} {
		in := Input{Key: tc.code, args: M{"code": tc.code}}
		before := calls.Load()
		out, err := a.call(ctx, p, tool, in)
		if err != nil || out.Status != "PENDING_APPROVAL" || calls.Load() != before {
			t.Fatal("pending", out, err)
		}
		jobs, err := a.jobs(ctx, Actor{"review", "reviewer"}, false)
		if err != nil || len(jobs) == 0 || jobs[0]["arguments"].(M)["code"] != tc.code {
			t.Fatal("approval view", err)
		}
		cmd := decision{out.ID, jobs[0]["digest"].(string), "approve", "reviewed"}
		if a.decide(ctx, Actor{"owner", "reviewer"}, cmd) != denied {
			t.Fatal("self approval")
		}
		if tc.code == "reject" {
			cmd.Action = "reject"
		}
		if err := a.decide(ctx, Actor{"review", "reviewer"}, cmd); err != nil {
			t.Fatal(err)
		}
		if tc.code == "revoke" {
			s, e := a.state(ctx)
			if e != nil {
				t.Fatal(e)
			}
			delete(s.Grants, grant)
			if _, err := a.DB.Exec(ctx, "UPDATE control SET data=$1", s); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := a.DB.Exec(ctx, "UPDATE calls SET due=now() WHERE id=$1", out.ID); err != nil {
			t.Fatal(err)
		}
		a.work(ctx)
		var status string
		if err := a.DB.QueryRow(ctx, "SELECT status FROM calls WHERE id=$1", out.ID).Scan(&status); err != nil || status != tc.status || calls.Load() != tc.count {
			t.Fatal(tc, status, calls.Load(), err)
		}
		if status == "SUCCESS" || status == "UNKNOWN" {
			dup, err := a.call(ctx, p, tool, in)
			if err != nil || dup.ID != out.ID || dup.Status != status || calls.Load() != tc.count {
				t.Fatal("replay", dup, err)
			}
			result, err := a.status(ctx, p, out.ID)
			if err != nil || result.Status != status || status == "SUCCESS" && (result.ReceiptID != 71 || result.Ref == "") {
				t.Fatal("receipt", result, err)
			}
			if status == "UNKNOWN" {
				if tc.code == "lost" {
					testReceiptRecovery(t, a, p, out.ID, cmd.Digest)
				} else {
					got, err := a.recoverMCP(ctx, "", "gateway")
					if err != nil || got["status"] != "SUCCESS" || got["receipt"] != int64(72) {
						t.Fatal("automatic receipt", got, err)
					}
				}
				if calls.Load() != tc.count {
					t.Fatal("replayed write")
				}
			}
		}
	}
}

func testReceiptRecovery(t *testing.T, a *App, p Identity, id, hash string) {
	t.Helper()
	ctx := t.Context()
	result, err := a.recoverMCP(ctx, "", "gateway")
	if err != nil || result["status"] != "UNKNOWN" || result["retry"] != true {
		t.Fatal("pending", result, err)
	}
	if _, e := a.recoverMCP(ctx, "", "gateway"); e != conflict {
		t.Fatal("backoff", e)
	}
	// Simulate a replica dying after acquiring a lease.
	var old receiptClaim
	old.id = id
	old.attempt = 1
	if err := a.DB.QueryRow(ctx, "UPDATE calls SET receipt_next=now(),receipt_lease=now()+interval '25 seconds',fence=fence+1 WHERE id=$1 RETURNING fence", id).Scan(&old.fence); err != nil {
		t.Fatal(err)
	}
	if _, err := a.recoverMCP(ctx, "", "gateway"); err != conflict {
		t.Fatal("duplicate claim", err)
	}
	if _, err := a.DB.Exec(ctx, "UPDATE calls SET receipt_lease=now()-interval '1 second' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	result, err = a.recoverMCP(ctx, "", "gateway")
	if err != nil || result["status"] != "UNKNOWN" || result["retry"] != false {
		t.Fatal("wrong receipt", result, err)
	}
	if _, e := a.finishReceipt(ctx, old, "stale", receiptOutcome{Status: "FAILED"}, "stale", false); e != conflict {
		t.Fatal("stale completion", e)
	}
	if _, e := a.recoverMCP(ctx, "", "gateway"); e != conflict {
		t.Fatal("anomaly should stop automatic polling", e)
	}
	result, err = a.reconcile(ctx, Actor{"ops", "operator"}, decision{id, hash, "reconcile", "verified upstream"})
	if err != nil || result["status"] != "SUCCESS" {
		t.Fatal("manual recheck", result, err)
	}
	final, err := a.status(ctx, p, id)
	if err != nil || final.ReceiptID != 72 || final.Status != "SUCCESS" {
		t.Fatal("recovered", final, err)
	}
	var count int
	if err := a.DB.QueryRow(ctx, "SELECT count(*) FROM events WHERE target=$1 AND action='mcp.receipt.result'", id).Scan(&count); err != nil || count != 3 {
		t.Fatal("audit", count, err)
	}
}
