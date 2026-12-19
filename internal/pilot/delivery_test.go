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
}
