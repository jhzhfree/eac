package pilot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestChannelOutbox(t *testing.T) {
	ctx := t.Context()
	a := App{DB: isolatedDB(t)}
	secret := iam.ID()
	path := t.TempDir() + "/token"
	if os.WriteFile(path, []byte(secret), 0600) != nil {
		t.Fatal("token")
	}
	hook := deliveryChannel{Kind: "webhook", Endpoint: "https://hooks.example", Path: "/notify", Network: "10.0.0.0/8", System: "assets", TokenFile: path}
	robot := deliveryChannel{Kind: "feishu", Endpoint: "https://open.feishu.cn", Network: "10.0.0.0/8", System: "assets", TokenFile: path}
	other := hook
	other.System = "another"
	cfg, _ := json.Marshal(map[string]deliveryChannel{"hook": hook, "bot": robot, "other": other})
	if a.RegisterChannels(strings.Replace(string(cfg), "/notify", "/../untrusted", 1)) == nil || a.RegisterChannels(string(cfg)) != nil {
		t.Fatal("config")
	}
	var hooks, bots atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), r.Header.Get("Idempotency-Key")) || r.Header.Get("Idempotency-Key") == "" || strings.Contains(string(body), "private") || strings.Contains(string(body), secret) {
			t.Error("payload")
		}
		switch r.URL.Path {
		case "/notify":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				t.Error("auth")
			}
			if hooks.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
		case "/open-apis/bot/v2/hook/" + secret:
			if r.Header.Get("Authorization") != "" {
				t.Error("auth isolation")
			}
			if bots.Add(1) == 1 {
				write(w, 200, M{"code": 1})
				return
			}
			write(w, 200, M{"code": 0})
		default:
			t.Error("unexpected destination")
		}
	}))
	defer srv.Close()
	for _, c := range a.channels {
		c.backend.Endpoint = srv.URL
		c.backend.client.Transport = srv.Client().Transport
	}
	old := Release{ID: "base", Manifest: Manifest{System: "assets", Service: "inventory", Tool: "lookup"}, Author: "private"}
	enqueue := func(commit bool) {
		tx, e := a.DB.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		if e = a.notifyContract(ctx, tx, old, "new", "activate", "breaking", audience{}); e != nil {
			t.Fatal(e)
		}
		if commit && tx.Commit(ctx) != nil {
			t.Fatal("commit")
		}
	}
	enqueue(false)
	if more, e := a.deliverOne(ctx); more || e != nil {
		t.Fatal("rolled back", e)
	}
	enqueue(true)
	run := func() {
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if _, e := a.deliverOne(ctx); e != nil {
					t.Error("dispatch", e)
				}
			})
		}
		wg.Wait()
	}
	run()
	if hooks.Load() != 1 || bots.Load() != 1 {
		t.Fatal("fanout")
	}
	if _, e := a.DB.Exec(ctx, "UPDATE eac_delivery SET due=now()"); e != nil {
		t.Fatal(e)
	}
	run()
	var n int
	if e := a.DB.QueryRow(ctx, "SELECT count(*) FROM eac_delivery WHERE sent IS NOT NULL AND attempts=2").Scan(&n); e != nil || n != 2 || hooks.Load() != 2 || bots.Load() != 2 {
		t.Fatal("delivery", e, n)
	}
	enqueue(true)
	a.channels["hook"].Path = "/changed"
	delete(a.channels, "bot")
	run()
	if hooks.Load() != 2 || bots.Load() != 2 {
		t.Fatal("configuration drift")
	}
	var id string
	if e := a.DB.QueryRow(ctx, `UPDATE eac_delivery SET attempts=6,due=now()-interval '11 minutes' WHERE sent IS NULL AND channel='hook' RETURNING notice::text`).Scan(&id); e != nil {
		t.Fatal(e)
	}
	run()
	if hooks.Load() != 2 {
		t.Fatal("pin drift")
	}
	a.channels["hook"].Path = "/notify"
	run()
	if hooks.Load() != 3 {
		t.Fatal("missing automatic compensation")
	}
	enqueue(true)
	if e := a.DB.QueryRow(ctx, `UPDATE eac_delivery SET generation=1,attempts=6,due=now()-interval '11 minutes' WHERE sent IS NULL AND channel='hook' RETURNING notice::text`).Scan(&id); e != nil {
		t.Fatal(e)
	}
	run()
	if hooks.Load() != 3 {
		t.Fatal("unbounded retries")
	}
	a.Users = map[string]string{"outside": "operator@other", "ops": "operator@assets"}
	list, e := a.deliveries(httptest.NewRequest("GET", "/", nil), Actor{"ops", "auditor"})
	data, _ := json.Marshal(list)
	if e != nil || !strings.Contains(string(data), id) || strings.Contains(string(data), secret) {
		t.Fatal("list", e)
	}
	replay := func(u Actor) error {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"notice":"`+id+`","channel":"hook","generation":1,"reason":"repaired"}`))
		_, e := a.deliveries(r, u)
		return e
	}
	ops := Actor{"ops", "operator"}
	bad := httptest.NewRequest("POST", "/", strings.NewReader(`{"notice":"`+id+`","channel":"hook","generation":0,"Generation":1,"reason":"fixed"}`))
	if _, e = a.deliveries(bad, ops); e != invalid {
		t.Fatal("duplicate generation", e)
	}
	hidden, e := a.deliveries(httptest.NewRequest("GET", "/", nil), Actor{"outside", "operator"})
	masked, _ := json.Marshal(hidden)
	if e != nil || strings.Contains(string(masked), id) {
		t.Fatal("out-of-scope failure")
	}
	if replay(Actor{"outside", "operator"}) != denied || replay(Actor{"audit", "auditor"}) != denied {
		t.Fatal("scope")
	}
	a.channels["hook"].Path = "/changed"
	if replay(ops) != conflict {
		t.Fatal("pin")
	}
	a.channels["hook"].Path = "/notify"
	result := make(chan error, 2)
	for range 2 {
		go func() { result <- replay(ops) }()
	}
	x, y := <-result, <-result
	if !(x == nil && y == conflict || x == conflict && y == nil) {
		t.Fatal("replay", x, y)
	}
	run()
	if hooks.Load() != 4 || replay(ops) != conflict {
		t.Fatal("duplicate")
	}
	if e = a.DB.QueryRow(ctx, `SELECT count(*) FROM events WHERE action IN ('contract.redeliver','contract.compensate')`).Scan(&n); e != nil || n != 2 {
		t.Fatal("audit", e, n)
	}
}
