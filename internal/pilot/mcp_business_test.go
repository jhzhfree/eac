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
	t.Run("local", func(t *testing.T) { businessMCP(t, false) })
	t.Run("worker", func(t *testing.T) { businessMCP(t, true) })
}
func businessMCP(t *testing.T, remote bool) {
	db := isolatedDB(t)
	ctx := t.Context()
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("isolated Redis")
	}
	secret := iam.ID()
	var calls, requests atomic.Int32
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
			result["tools"] = []M{{"name": "lookup", "description": "Find stock", "inputSchema": schema, "annotations": M{"readOnlyHint": !drift.Load()}}}
		case "tools/call":
			if r.Header.Get("X-EAC-Subject") != "agent" || r.Header.Get("X-EAC-Project") != "ops" || msg.Params.Name != "lookup" || len(msg.Params.Arguments) != 1 {
				t.Error("scope")
			}
			calls.Add(1)
			item := M{"owner": "agent", "site": "ops", "name": "laptop", "available": 4, "private": "hidden"}
			if msg.Params.Arguments["code"] == "B" {
				item["site"] = "other"
			}
			data := M{"assets": []M{item}}
			if msg.Params.Arguments["code"] == "text" {
				raw, _ := json.Marshal(data)
				result["content"] = []M{{"type": "text", "text": string(raw)}}
			} else {
				result["structuredContent"] = data
			}
		default:
			t.Error("unexpected method")
		}
		write(w, 200, M{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer upstream.Close()
	a := App{DB: db, Cache: redis.NewClient(&redis.Options{Addr: cache}), Backend: &Backend{Zone: "local", Environment: "test"}}
	defer a.Cache.Close()
	raw, err := os.ReadFile("../../examples/assets/federation.json")
	if err != nil || a.RegisterSources(string(raw)) == nil {
		t.Fatal("missing credential")
	}
	config := strings.Replace(string(raw), `"stock": {`, `"stock":{"token":"`+secret+`",`, 1)
	if a.RegisterSources(strings.Replace(config, "/mcp", "/mcp/../other", 1)) == nil {
		t.Fatal("unsafe path")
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
		worker := &App{Backend: &Backend{Zone: region, Environment: "test"}, sources: a.sources}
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
	rev := run("author", Command{Action: "candidate", Manifest: m})
	before := requests.Load()
	body, _ := json.Marshal(M{"Profile": "sandbox", "Revision": rev, "Input": M{"code": "A"}, "Response": M{"assets": []M{{"owner": "test-instance", "site": "sandbox", "name": "fan", "available": 1, "private": "hidden"}}}})
	mock, e := a.simulate(ctx, Actor{"author", "author"}, body)
	payload, _ := json.Marshal(mock)
	if e != nil || mock["responseChecked"] != true || requests.Load() != before || strings.Contains(string(payload), "hidden") || !strings.Contains(string(payload), "fan") {
		t.Fatal("MCP sandbox", e)
	}
	run("reviewer", Command{Action: "approve", ID: rev})
	run("operator", Command{Action: "activate", ID: rev})
	grant := run("author", Command{Action: "subscribe", Grant: Grant{Release: rev, Instance: "agent", Account: "warehouse", Action: "both", Expires: time.Now().Unix() + 120}})
	run("reviewer", Command{Action: "grant", ID: grant})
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
	if !strings.Contains(call(read, `{"code":"A"}`, 200), "laptop") {
		t.Fatal("projection")
	}

	call(read, `{"code":"A","project":"other"}`, 400)
	call(read, `{"code":1}`, 400)
	if !strings.Contains(call("/mcp/inventory", `{"jsonrpc":"2.0","method":"tools/call","id":1,"params":{"name":"lookup","arguments":{"code":"text"}}}`, 200), "structuredContent") {
		t.Fatal("MCP")
	}
	if calls.Load() != 2 {
		t.Fatal("unvalidated call")
	}
	call(read, `{"code":"B"}`, 403)
	call(read, `{"code":"A"}`, 403)
	if calls.Load() != 3 {
		t.Fatal("quarantine")
	}
	drift.Store(true)
	if _, err = f.inspect(ctx); err != denied {
		t.Fatal("write drift")
	}
}
