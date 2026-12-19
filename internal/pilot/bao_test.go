package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func openTestQueue(t *testing.T, a *App) {
	t.Helper()
	key := t.TempDir() + "/key"
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil || os.WriteFile(key, []byte(iam.ID()), 0600) != nil || a.OpenLeaseQueue(dir, key) != nil {
		t.Fatal("queue")
	}
	f := a.bao.queue.dir
	t.Cleanup(func() { f.Close() })
}

func mockBao(t *testing.T, a *App, handler http.HandlerFunc) {
	t.Helper()
	token := iam.ID()
	path := t.TempDir() + "/token"
	if os.WriteFile(path, []byte(token), 0600) != nil {
		t.Fatal("token")
	}
	cfg, _ := json.Marshal(baoConfig{Endpoint: "https://bao.example:8200", Network: "10.0.0.0/8", TokenFile: path, Mount: "kv", Roles: map[string]leaseRole{"reader": {System: "assets", Name: "service", Project: "ops", Auth: "bearer", Mount: "apps", Field: "key", Endpoint: a.rest["assets"].Endpoint}}})
	if err := a.RegisterBao(string(cfg)); err != nil {
		t.Fatal(err)
	}
	openTestQueue(t, a)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != token {
			t.Error("token")
			w.WriteHeader(403)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	a.bao.backend.Endpoint = srv.URL
	a.bao.backend.client = srv.Client()
}
func TestBao(t *testing.T) {
	a := App{Backend: &Backend{Zone: "local", Environment: "test", Writes: true}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("profile")
	}
	secret := iam.ID()
	var revokes atomic.Int32
	mockBao(t, &a, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/kv/data/test/local/assets/service":
			json.NewEncoder(w).Encode(M{"data": M{"metadata": M{"version": 2}, "data": credentialDocument{System: "assets", Auth: "bearer", Project: "ops", Environment: "test", Zone: "local", Endpoint: "https://assets.example", Name: "service", Secret: secret}}})
		case "/v1/apps/creds/reader":
			json.NewEncoder(w).Encode(M{"lease_id": "apps/creds/reader/123", "lease_duration": 60, "data": M{"key": secret}})
		case "/v1/sys/leases/revoke":
			var body M
			if r.Method != "PUT" || json.NewDecoder(r.Body).Decode(&body) != nil || body["lease_id"] != "apps/creds/reader/123" || body["sync"] != true {
				t.Error("bad revoke")
			}
			if revokes.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
		default:
			t.Error("path", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	b := AccountBinding{System: "assets", Name: "service", Auth: "bearer", Project: "ops", Version: "bao:1"}
	resolve := func() (*restProfile, error) { return a.resolve(t.Context(), a.rest["assets"].bind(b)) }
	if _, e := resolve(); e == nil {
		t.Fatal("stale")
	}
	b.Version = "bao:2"
	m, e := resolve()
	if e != nil || m.secret != secret {
		t.Fatal(e)
	}
	b.Version = "lease:reader"
	m, e = resolve()
	if e != nil || m.secret != secret {
		t.Fatal(e)
	}
	m.finish()
	if len(a.bao.pending) != 1 {
		t.Fatal("pending")
	}
	q := a.bao.queue
	dir := q.dir.Name()
	entries, e := os.ReadDir(dir)
	if e != nil || len(entries) != 1 {
		t.Fatal("journal")
	}
	path := filepath.Join(dir, entries[0].Name())
	raw, e := os.ReadFile(path)
	if e != nil || bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("apps/creds/reader")) {
		t.Fatal("plaintext")
	}
	cfg, _ := json.Marshal(a.bao.cfg)
	old := a.bao
	if a.RegisterBao(string(cfg)) != nil {
		t.Fatal("restart")
	}
	a.bao.backend = old.backend
	key := t.TempDir() + "/key"
	if os.WriteFile(key, []byte(q.codec.StorageKey), 0600) != nil || a.OpenLeaseQueue(dir, key) == nil {
		t.Fatal("exclusive lock")
	}
	q.dir.Close()
	if os.WriteFile(key+".wrong", []byte(iam.ID()), 0600) != nil || a.OpenLeaseQueue(dir, key+".wrong") == nil {
		t.Fatal("wrong key")
	}
	if a.OpenLeaseQueue(dir, key) != nil || len(a.bao.pending) != 1 {
		t.Fatal("recovery")
	}
	recoveredDir := a.bao.queue.dir
	defer recoveredDir.Close()
	a.bao.retry(t.Context())
	if entries, e = os.ReadDir(dir); e != nil || len(entries) != 0 {
		t.Fatal("ack")
	}
	if revokes.Load() != 2 || len(a.bao.slots) != 0 || len(a.bao.pending) != 0 {
		t.Fatal("retry")
	}
	// Simulate a crash before the request defer runs.
	if _, e = resolve(); e != nil {
		t.Fatal(e)
	}
	if len(a.bao.pending) != 0 {
		t.Fatal("in-use lease queued early")
	}
	recoveredDir.Close()
	if a.RegisterBao(string(cfg)) != nil || a.OpenLeaseQueue(dir, key) != nil {
		t.Fatal("restart before finish")
	}
	defer a.bao.queue.dir.Close()
	a.bao.backend = old.backend
	a.bao.retry(t.Context())
	if revokes.Load() != 3 || len(a.bao.slots) != 0 {
		t.Fatal("in-flight recovery")
	}
	b.Project = "other"
	if _, e = resolve(); e == nil {
		t.Fatal("wrong project")
	}
}

// TestBaoLive runs only inside tests/standard/bao.sh's disposable network.
func TestBaoLive(t *testing.T) {
	host := os.Getenv("EAC_TEST_BAO_HOST")
	if host == "" {
		t.Skip("requires isolated OpenBao fixture")
	}
	if !valid(host) {
		t.Fatal("fixture hostname")
	}
	a := App{Backend: &Backend{Environment: "test", Zone: "local", Writes: true}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("profile")
	}
	cfg, _ := json.Marshal(baoConfig{Endpoint: "https://" + host + ":8200", Network: os.Getenv("EAC_TEST_BAO_CIDR"), TokenFile: "/fixture/token", Mount: "secret", Roles: map[string]leaseRole{"reader": {System: "assets", Name: "service", Project: "ops", Auth: "bearer", Mount: "database", Field: "password", Endpoint: "https://assets.example"}}})
	if err := a.RegisterBao(string(cfg)); err != nil {
		t.Fatal(err)
	}
	phase := os.Getenv("EAC_TEST_BAO_PHASE")
	if phase == "dbcrash" || phase == "dbrecover" {
		db, err := pgxpool.New(t.Context(), os.Getenv("EAC_TEST_DATABASE"))
		if err != nil {
			t.Fatal("fixture database")
		}
		defer db.Close()
		if _, err = db.Exec(t.Context(), leaseSchema); err != nil {
			t.Fatal(err)
		}
		a.DB = db
		t.Setenv("EAC_LEASE_MODE", "postgres")
		t.Setenv("EAC_LEASE_KEY_FILE", "/fixture/queue.key")
		closeQueue, err := a.ConfigureLeaseQueue()
		defer closeQueue()
		if err != nil {
			t.Fatal(err)
		}
		if phase == "dbrecover" {
			q := a.bao.database.db
			var due time.Time
			if q.QueryRow(t.Context(), "SELECT due FROM eac_lease WHERE due>now()").Scan(&due) != nil {
				t.Fatal("missing initial protection")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			done := make(chan struct{})
			go func() { defer close(done); a.RunLeaseCleanup(ctx) }()
			defer func() { cancel(); <-done }()
			t.Log("watcher connected to primary")
			for {
				select {
				case <-ctx.Done():
					t.Fatal("takeover timeout")
				case <-time.After(time.Second):
					var n int
					var host string
					if q.QueryRow(ctx, "SELECT count(*),host(inet_server_addr()) FROM eac_lease").Scan(&n, &host) != nil {
						continue
					}
					if n == 0 {
						if time.Now().Before(due) || host != os.Getenv("EAC_TEST_PROMOTED") {
							t.Fatal("early or wrong-host takeover")
						}
						t.Logf("natural takeover on promoted standby, %s after due", time.Since(due).Round(time.Millisecond))
						return
					}
				}
			}
		}
	} else if phase == "" {
		openTestQueue(t, &a)
	} else {
		replica := "first"
		if phase == "takeover" {
			replica = "second"
		}
		if err := a.OpenReplicaQueue("/fixture/leases", "/fixture/queue.key", replica); err != nil {
			t.Fatal("persistent queue", err)
		}
		switch phase {
		case "inventory":
			a.bao.cfg.Reconcile = []string{"reader"}
			a.sweepLeases(t.Context())
			if len(a.bao.pending) != 1 {
				t.Fatal("missing compensation")
			}
			a.bao.retry(t.Context())
			if len(a.bao.pending) != 0 {
				t.Fatal("compensation not confirmed")
			}
			return
		case "takeover":
			a.sweepLeases(t.Context())
			files, e := os.ReadDir("/fixture/leases/first")
			if e != nil || len(files) != 0 {
				t.Fatal("failed takeover")
			}
			return
		case "restart":
			if len(a.bao.pending) != 1 {
				t.Fatal("missing pending lease")
			}
			a.bao.retry(t.Context())
			if len(a.bao.pending) != 0 || len(a.bao.slots) != 0 {
				t.Fatal("lease not acknowledged")
			}
			return
		case "crash":
		default:
			t.Fatal("fixture phase")
		}
	}
	b := AccountBinding{System: "assets", Name: "service", Auth: "bearer", Project: "ops", Version: "bao:1"}
	p := a.rest["assets"].bind(b)
	first, e := a.resolve(t.Context(), p)
	if e != nil {
		t.Fatal("pinned KV", e)
	}
	next, n, e := a.bao.kv(t.Context(), p, true)
	if e != nil || n != 2 || next.secret == first.secret {
		t.Fatal("latest KV", e)
	}
	b.Version = "lease:reader"
	for range 2 {
		member, e := a.resolve(t.Context(), a.rest["assets"].bind(b))
		if e != nil || len(member.secret) != 40 {
			t.Fatal("issue", e)
		}
		if phase == "crash" || phase == "dbcrash" {
			os.Exit(42)
		}
		member.finish()
		if len(a.bao.slots) != 0 {
			t.Fatal("revocation unconfirmed")
		}
	}
}
