package pilot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
)

func TestOnlineRotation(t *testing.T) {
	for _, zone := range []string{"local", "branch"} {
		t.Run(zone, func(t *testing.T) {
			db := isolatedDB(t)
			ctx := t.Context()
			cache := os.Getenv("EAC_TEST_REDIS")
			if cache == "" {
				t.Skip("isolated Redis required")
			}
			a := &App{Backend: &Backend{Environment: "test", Zone: "local", Writes: true}, DB: db, Cache: redis.NewClient(&redis.Options{Addr: cache})}
			defer a.Cache.Close()
			executor := a
			cfg := strings.Replace(assetProfile, `"health":`, `"zone":"`+zone+`","health":`, 1)
			vault := `{"assetKey":"` + iam.ID() + `"}`
			if zone != "local" {
				if a.RegisterREST(cfg, "") != nil {
					t.Fatal()
				}
				executor = &App{Backend: &Backend{Environment: "test", Zone: zone, Writes: true}}
			}
			if executor.RegisterREST(cfg, vault) != nil {
				t.Fatal()
			}
			first, second := iam.ID(), iam.ID()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				token := r.Header.Get("X-API-Key")
				if token != first && token != second {
					w.WriteHeader(401)
					return
				}
				if r.URL.Path == "/health" {
					write(w, 200, M{})
					return
				}
				label := "first"
				if token == second {
					label = "second"
				}
				write(w, 200, M{"label": label, "subject": "agent", "project": "east"})
			}))
			defer server.Close()
			executor.rest["assets"].Endpoint = server.URL
			a.rest["assets"].Endpoint = server.URL
			executor.rest["assets"].backend.client = server.Client()
			executor.CredentialDir = t.TempDir()
			var bad atomic.Bool
			bad.Store(true)
			mockBao(t, executor, func(w http.ResponseWriter, r *http.Request) {
				v, key := 2, first
				if bad.Load() {
					key = iam.ID()
				}
				if r.URL.Query().Get("version") == "1" {
					v, key = 1, second
				}
				write(w, 200, M{"data": M{"metadata": M{"version": v}, "data": credentialDocument{System: "assets", Auth: "apiKey", Project: "east", Environment: "test", Zone: zone, Endpoint: server.URL, Name: "branchUser", Secret: key}}})
			})
			if executor != a {
				startWorker(t, a, executor)
			}
			s, err := a.state(ctx)
			if err != nil {
				t.Fatal(err)
			}
			x := System{Code: "assets", Zone: zone, Environment: "test"}
			s.Systems["assets"] = x
			if _, err = db.Exec(ctx, "UPDATE control SET data=$1", s); err != nil {
				t.Fatal(err)
			}
			m, err := parseDocument(importRequest{System: "assets", Service: "inventory", Dynamic: true, OperationID: "lookup", Document: json.RawMessage(assetDoc)})
			if err != nil {
				t.Fatal(err)
			}
			r := Release{Manifest: m, ID: a.revision(m, x)}
			dir := filepath.Join(executor.CredentialDir, "assets", "branchUser")
			if os.MkdirAll(dir, 0700) != nil {
				t.Fatal()
			}
			prepare := func(secret string) AccountBinding {
				raw, _ := json.Marshal(M{"name": "branchUser", "system": "assets", "project": "east", "zone": zone, "environment": "test", "endpoint": server.URL, "auth": "apiKey", "secret": secret})
				pin := iam.Hash(string(raw))
				if err := os.WriteFile(filepath.Join(dir, pin+".json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
				return AccountBinding{Name: "branchUser", System: "assets", Project: "east", Version: pin, Auth: "apiKey"}
			}
			version := 0
			run := func(user, role, action string, b AccountBinding) error {
				_, err := a.change(ctx, Actor{user, role}, Command{ID: "account/assets/branchUser", Reason: "test", Version: version, Binding: b, Action: action})
				if err == nil {
					version++
				}
				return err
			}
			stage := func(b AccountBinding) {
				t.Helper()
				if e := run("op", "operator", "accountStage", b); e != nil {
					t.Fatal(e)
				}
			}
			approve := func() error { return run("review", "reviewer", "accountApprove", AccountBinding{}) }
			read := func(want string) {
				t.Helper()
				snap, e := a.state(ctx)
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := json.Marshal(snap)
				if strings.Contains(string(raw), first) || strings.Contains(string(raw), second) {
					t.Fatal("credential persisted")
				}
				rows, _, e := a.routeREST(ctx, snap, r, "branchUser", "agent", iam.ID(), M{"code": "A"}, "invoke", func(context.Context) bool { return true })
				if want == "" {
					if e == nil {
						t.Fatal("unavailable version used")
					}
					return
				}
				if e != nil || len(rows) != 1 || rows[0]["label"] != want {
					t.Fatal(want, e)
				}
			}
			one, two := prepare(first), prepare(second)
			stage(one)
			read("")
			if run("op", "reviewer", "accountApprove", AccountBinding{}) != denied {
				t.Fatal("self approval")
			}
			if e := approve(); e != nil {
				t.Fatal(e)
			}
			read("first")
			stage(prepare(iam.ID()))
			if approve() == nil {
				t.Fatal("failed health check")
			}
			read("first")
			if run("review", "reviewer", "accountReject", AccountBinding{}) != nil {
				t.Fatal()
			}
			stage(two)
			read("first")
			if e := approve(); e != nil {
				t.Fatal(e)
			}
			read("second")
			if run("op", "operator", "accountStage", one) != conflict {
				t.Fatal("retired version reused")
			}
			if err := os.WriteFile(filepath.Join(dir, two.Version+".json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			read("")
			managed := two
			managed.Version = "bao:1"
			managed.AutoRotate = true
			stage(managed)
			if e := approve(); e != nil {
				t.Fatal(e)
			}
			read("second")
			id := "account/assets/branchUser"
			if e := a.rotateKV(ctx, id, managed); e == nil {
				t.Fatal("failed probe promoted")
			}
			read("second")
			bad.Store(false)
			if e := a.rotateKV(ctx, id, managed); e != nil {
				t.Fatal(e)
			}
			read("first")
			if e := a.rotateKV(ctx, id, managed); e != conflict {
				t.Fatal("stale", e)
			}
			got, e := a.state(ctx)
			if e != nil || got.Online[id].Version != "bao:2" || got.Version != version+1 {
				t.Fatal("rotation")
			}
			version++
			managed = got.Online[id]
			managed.AutoRotate = false
			stage(managed)
			if e := approve(); e != nil {
				t.Fatal(e)
			}
			read("first")
			got, e = a.state(ctx)
			if e != nil || got.Online[id] != managed || canRotate(got, id, managed) {
				t.Fatal("opt out")
			}
			managed.AutoRotate = true
			stage(managed)
			if e := approve(); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestAccountBoundaries(t *testing.T) {
	a := App{Backend: &Backend{Zone: "local", Environment: "test", Writes: true}, Users: map[string]string{"foreign": "operator@other"}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("profile")
	}
	s := State{Systems: map[string]System{"assets": {Code: "assets", Zone: "local", Environment: "test"}}}
	now := time.Now()
	b := AccountBinding{System: "assets", Name: "acct", Project: "team", Auth: "bearer", Version: iam.Hash(iam.ID())}
	cmd := Command{ID: accountKey("assets", "acct"), Action: "accountStage", Reason: "test", Binding: b}
	if _, e := a.apply(&s, Actor{"foreign", "operator"}, cmd, now); e != denied {
		t.Fatal("foreign operator")
	}
	if _, e := a.apply(&s, Actor{"op", "operator"}, cmd, now); e != nil {
		t.Fatal(e)
	}
	approve := Command{ID: cmd.ID, Action: "accountApprove", Reason: "test"}
	reviewer := Actor{"review", "reviewer"}
	if _, e := a.apply(&s, reviewer, approve, now); e != denied {
		t.Fatal("unprobed candidate")
	}
	approve.probed = digest(s.PendingAccounts[cmd.ID])
	if _, e := a.apply(&s, reviewer, approve, now.Add(24*time.Hour)); e != denied {
		t.Fatal("expired candidate")
	}
	if _, e := a.apply(&s, reviewer, approve, now); e != nil {
		t.Fatal(e)
	}
	cmd.Binding.Write = true
	cmd.Binding.Version = iam.Hash(iam.ID())
	if _, e := a.apply(&s, Actor{"op", "operator"}, cmd, now); e != denied {
		t.Fatal("rotation elevated write access")
	}
}
