package pilot

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIssuerRotation(t *testing.T) {
	var current atomic.Value
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { write(w, 200, M{"keys": []any{current.Load()}}) }))
	defer provider.Close()
	old := keyClient
	keyClient = provider.Client()
	defer func() { keyClient = old }()
	a := App{Strict: true, Issuer: provider.URL, IDP: provider.URL, Audience: "machine"}
	a.initAuth()
	encode := base64.RawURLEncoding.EncodeToString
	issue := func() string {
		key, e := rsa.GenerateKey(rand.Reader, 2048)
		if e != nil {
			t.Fatal(e)
		}
		current.Store(M{"kid": "active", "kty": "RSA", "alg": "RS256", "n": encode(key.N.Bytes()), "e": "AQAB"})
		claims, _ := json.Marshal(M{"iss": provider.URL, "aud": "machine", "sub": "one", "exp": time.Now().Unix() + 60})
		msg := encode([]byte(`{"alg":"RS256","kid":"active"}`)) + "." + encode(claims)
		h := sha256.Sum256([]byte(msg))
		sig, e := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
		if e != nil {
			t.Fatal(e)
		}
		return msg + "." + encode(sig)
	}
	accepts := func(token string) bool {
		ctx := t.Context()
		_, e := a.verifier(ctx, "machine", a.auth.machine).Verify(ctx, token)
		return e == nil
	}
	first := issue()
	if !accepts(first) || !a.online(t.Context()) {
		t.Fatal("initial")
	}
	second := issue()
	if accepts(first) || !accepts(second) {
		t.Fatal("rotation")
	}
	provider.Close()
	if accepts(second) || a.online(t.Context()) {
		t.Fatal("issuer offline")
	}
}
func TestGatedRecovery(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	for range 2 {
		if e := Migrate(ctx, db); e != nil {
			t.Fatal(e)
		}
	}
	a := App{DB: db, Strict: true, StorageKey: iam.ID()}
	if e := db.QueryRow(ctx, "SELECT epoch FROM eac_guard").Scan(&a.Epoch); e != nil || a.openGate(ctx) {
		t.Fatal("closed", e)
	}
	blob, e := a.seal("old", M{"request": "test"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, `INSERT INTO calls(id,status,started,sealed) VALUES('old','RUNNING',now()-interval '1 minute',$1),('live','RUNNING',now(),null)`, blob); e != nil {
		t.Fatal(e)
	}
	a.PreviousKey, a.StorageKey = a.StorageKey, iam.ID()
	cursor, e := a.Rekey(ctx, "")
	if e != nil || cursor != "old" {
		t.Fatal(e)
	}
	if _, e = a.Rekey(ctx, cursor); e != nil {
		t.Fatal(e)
	}
	a.PreviousKey = ""
	var v M
	if e = db.QueryRow(ctx, "SELECT sealed FROM calls WHERE id='old'").Scan(&blob); e != nil || a.open("old", blob, &v) != nil || v["request"] != "test" {
		t.Fatal("rotation", e)
	}
	if _, e = db.Exec(ctx, "UPDATE eac_guard SET ready=true"); e != nil || !a.openGate(ctx) {
		t.Fatal("open", e)
	}
	if _, err := a.runtimeState(ctx); err != nil {
		t.Fatal("active snapshot", err)
	}
	if _, e = a.Rekey(ctx, ""); e == nil {
		t.Fatal("live rekey")
	}
	if _, e = db.Exec(ctx, "UPDATE eac_guard SET epoch=gen_random_uuid()::text"); e != nil || a.openGate(ctx) {
		t.Fatal("stale replica", e)
	}
	if _, err := a.runtimeState(ctx); err != unavailable {
		t.Fatal("cached snapshot survived epoch change", err)
	}
	a.Strict = false
	var status string
	for range 2 {
		a.work(ctx)
	}
	if e = db.QueryRow(ctx, "SELECT string_agg(status,',' ORDER BY id) FROM calls").Scan(&status); e != nil || status != "RUNNING,UNKNOWN" {
		t.Fatal(status, e)
	}
}
func largeCatalog() (*App, State) {
	a := &App{Backend: &Backend{Zone: "desk"}}
	s := State{Devices: map[string]Device{}, Releases: map[string]Release{}, Active: map[string]string{}, Grants: map[string]Subscription{}, Systems: map[string]System{"desk": {Zone: "desk"}}}
	for i := range 1000 {
		id := fmt.Sprintf("a%04d", i)
		s.Devices[id] = Device{Credential: iam.Credential{KeyHash: "hash", PublicKey: "key"}}
		m := Manifest{Service: "svc", Tool: "list" + id, System: "desk", Operation: "list"}
		r := Release{Manifest: m, ID: a.revision(m, s.Systems["desk"]), Status: "approved"}
		s.Releases[r.ID] = r
		s.Active[r.key()] = r.ID
		holder := "a0000"
		if i%2 == 1 {
			holder = id
		}
		s.Grants[id] = Subscription{Grant: Grant{Instance: holder, Release: r.ID, Action: "both", Expires: time.Now().Unix() + 600}, Status: "approved"}
	}
	return a, s
}
func TestCatalogCapacity(t *testing.T) {
	a, s := largeCatalog()
	for _, id := range []string{"a0000", "a0001", "unknown"} {
		rows := a.catalog(s, Identity{ID: id}, "svc", nil)
		if len(rows) != map[string]int{"a0000": 500, "a0001": 1}[id] {
			t.Fatal(id, len(rows))
		}
		if id == "a0001" && !strings.HasSuffix(rows[0]["name"].(string), id) {
			t.Fatal("scope")
		}
	}
}
func BenchmarkAuthorizedCatalog(b *testing.B) {
	a, s := largeCatalog()
	b.ResetTimer()
	for range b.N {
		a.catalog(s, Identity{ID: "a0000"}, "svc", nil)
	}
}

func TestCallRecoveryFence(t *testing.T) {
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, M{"keys": []M{{"kty": "RSA", "n": "AQAB", "e": "AQAB"}}})
	}))
	defer provider.Close()
	old := keyClient
	keyClient = provider.Client()
	defer func() { keyClient = old }()
	db := isolatedDB(t)
	a := App{DB: db, Strict: true, Epoch: "test", IDP: provider.URL}
	handler := a.Handler(t.TempDir())
	if _, err := db.Exec(t.Context(), ProductionSchema); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		ready bool
		epoch string
		want  int
	}{
		{false, "test", 503}, {true, "test", 401}, {true, "changed", 503}, {false, "test", 503},
	} {
		if _, err := db.Exec(t.Context(), "UPDATE eac_guard SET ready=$1,epoch=$2", step.ready, step.epoch); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/call/desk/list", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != step.want {
			t.Fatalf("gate %+v got %d", step, out.Code)
		}
	}
}

func TestSnapshotQueue(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	if db.Config().MaxConns > 32 {
		t.Skip("requires small isolated pool")
	}
	app := App{DB: db}
	if _, err := app.runtimeState(ctx); err != nil {
		t.Fatal(err)
	}
	var release []func()
	defer func() {
		for _, f := range release {
			f()
		}
	}()
	var held *pgxpool.Conn
	for range db.Config().MaxConns {
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, c.Release)
		held = c
	}
	results := make(chan bool, 8)
	for range 8 {
		go func() {
			state, err := app.runtimeState(ctx)
			results <- err == nil && state.Blocked["device/test"]
		}()
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		g := app.pendingRead.Load()
		if g != nil && g.waiters.Load() == 7 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reads did not join")
		}
		time.Sleep(time.Millisecond)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := app.runtimeState(cancelCtx); err != unavailable {
		t.Fatal("cancel accepted")
	}
	if _, err := held.Exec(ctx, `UPDATE control SET data=jsonb_set(data,'{Blocked,device/test}','true')`); err != nil {
		t.Fatal(err)
	}
	held.Release()
	release = release[:len(release)-1]
	for range 8 {
		if !<-results {
			t.Fatal("revocation missed while waiting")
		}
	}
	if app.pendingRead.Load() != nil {
		t.Fatal("completed query still joinable")
	}
	// Exhaust the pool again and cancel only the leader.
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	leader, stop := context.WithCancel(ctx)
	defer stop()
	rejected := make(chan error, 1)
	go func() { _, err := app.runtimeState(leader); rejected <- err }()
	waitFor := func(want int32) {
		t.Helper()
		until := time.Now().Add(3 * time.Second)
		for {
			if g := app.pendingRead.Load(); g != nil && g.waiters.Load() == want {
				return
			}
			if time.Now().After(until) {
				t.Fatal("missing group", want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitFor(0)
	go func() {
		state, err := app.runtimeState(ctx)
		results <- err == nil && state.Blocked["device/test"]
	}()
	waitFor(1)
	stop()
	if err := <-rejected; err != unavailable {
		t.Fatal("cancelled leader", err)
	}
	c.Release()
	if !<-results {
		t.Fatal("cancelled leader poisoned live read")
	}
}
