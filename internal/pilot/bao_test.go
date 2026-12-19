package pilot

import (
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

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
	a.bao.retry(t.Context())
	if revokes.Load() != 2 || len(a.bao.slots) != 0 || len(a.bao.pending) != 0 {
		t.Fatal("retry")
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
		member.finish()
		if len(a.bao.slots) != 0 {
			t.Fatal("revocation unconfirmed")
		}
	}
}
