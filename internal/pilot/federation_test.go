package pilot

import (
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/redis/go-redis/v9"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestFederationDrift(t *testing.T) {
	db := isolatedDB(t)
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("requires disposable Redis")
	}
	ctx := t.Context()
	secret := iam.ID()
	var changed atomic.Bool
	var calls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp/upstream" || r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("credential isolation")
			w.WriteHeader(403)
			return
		}
		var msg struct {
			Method string
			Params struct{ Name string }
		}
		if json.NewDecoder(r.Body).Decode(&msg) != nil {
			t.Error("bad message")
			return
		}
		result := M{}
		switch msg.Method {
		case "tools/list":
			desc := "read"
			if changed.Load() {
				desc = "changed"
			}
			result["tools"] = []M{{"name": "not_allowed"}, {"name": "read", "description": desc, "inputSchema": schema("list"), "annotations": M{"readOnlyHint": true}}}
		case "tools/call":
			if msg.Params.Name != "read" {
				t.Error("unlisted tool")
			}
			calls.Add(1)
			raw, _ := json.Marshal(Result{Status: "SUCCESS", Items: []ticket.Item{{ID: 2, Project: "it", Requester: "agent", Title: "ok"}}})
			result["content"] = []M{{"type": "text", "text": string(raw)}}
		default:
			t.Error("unknown method")
		}
		write(w, 200, M{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	defer upstream.Close()
	f := &Source{Origin: upstream.URL, Service: "upstream", Tool: "read", Account: "desk", Token: secret, client: upstream.Client()}
	a := App{Backend: &Backend{}, DB: db, Cache: redis.NewClient(&redis.Options{Addr: cache}), sources: map[string]*Source{"external": f}, Accounts: map[string]ticket.Account{"desk": {Project: "it"}}}
	defer a.Cache.Close()
	obs, e := f.inspect(ctx)
	if e != nil {
		t.Fatal(e)
	}
	m := Manifest{System: "sys", Service: "svc", Tool: "list", Operation: "list", Source: "external", Pin: obs["pin"].(string)}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	d := Device{Credential: iam.Credential{PublicKey: "ok", KeyHash: "test"}}
	s.Devices["agent"] = d
	x := System{Code: "sys"}
	s.Systems["sys"] = x
	r := Release{Manifest: m, ID: a.revision(m, x), Status: "approved"}
	copySource := *f
	copySource.Origin = "https://changed.invalid"
	a.sources["external"] = &copySource
	if a.current(&s, r) {
		t.Fatal("destination drift")
	}
	copySource = *f
	copySource.AuthorizationVersion = "new"
	if a.current(&s, r) {
		t.Fatal("authorization drift")
	}
	a.sources["external"] = f
	s.Releases[r.ID] = r
	s.Active[r.key()] = r.ID
	until := time.Now().Unix() + 120
	s.Grants["read"] = Subscription{Grant: Grant{Instance: "agent", Account: "desk", Release: r.ID, Action: "both", Expires: until}, Status: "approved"}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	p := Identity{ID: "agent", Stamp: digest(d), Until: until}
	v, e := a.call(ctx, p, r.key(), Input{})
	if e != nil || len(v.Items) != 1 {
		t.Fatal("read", e)
	}
	for _, drift := range []bool{true, false} {
		changed.Store(drift)
		if _, e = a.call(ctx, p, r.key(), Input{}); e != denied {
			t.Fatal("not quarantined", e)
		}
	}
	for _, action := range []string{"activate", "canary"} {
		if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
			t.Fatal(e)
		}
		changed.Store(false)
		cmd := Command{ID: r.ID, Action: action}
		actor := Actor{"op", "operator"}
		if e = a.checkWriteSupport(ctx, actor, cmd); e != nil {
			t.Fatal(action, e)
		}
		changed.Store(true)
		if e = a.checkWriteSupport(ctx, actor, cmd); e != denied {
			t.Fatal("published after drift", action, e)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("upstream execution after drift")
	}
}
