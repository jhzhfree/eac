package pilot

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/redis/go-redis/v9"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func isolatedDB(t *testing.T) *pgxpool.Pool {
	return isolatedSchema(t, "test_"+iam.ID())
}
func isolatedSchema(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("EAC_TEST_DATABASE")
	if url == "" {
		t.Skip("requires disposable test PostgreSQL")
	}
	ctx := t.Context()
	cfg, e := pgxpool.ParseConfig(url)
	if e != nil {
		t.Fatal("database config")
	}
	if !valid(schema) {
		t.Fatal("invalid test schema")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	db, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	if _, e = db.Exec(ctx, "CREATE SCHEMA "+schema+";"+Schema+";"+StandardSchema); e != nil {
		t.Fatal(e)
	}
	return db
}
func TestLostReceiptRecovery(t *testing.T) {
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("requires disposable test Redis")
	}
	ctx := t.Context()
	db := isolatedDB(t)
	if _, e := db.Exec(ctx, ticket.Schema); e != nil {
		t.Fatal(e)
	}
	accounts := map[string]ticket.Account{"desk": {Token: strings.Repeat("x", 40), Project: "ops", Write: true}}
	backend := ticket.Service{DB: db, Accounts: accounts}
	var count atomic.Int32
	// Commit the real ticket in PostgreSQL but disconnect before sending its response.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			count.Add(1)
			backend.ServeHTTP(httptest.NewRecorder(), r)
			conn, _, e := w.(http.Hijacker).Hijack()
			if e == nil {
				conn.Close()
			}
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer server.Close()
	newApp := func() *App {
		client := redis.NewClient(&redis.Options{Addr: cache})
		t.Cleanup(func() { client.Close() })
		return &App{DB: db, Cache: client, StorageKey: strings.Repeat("s", 48), Accounts: accounts, Backend: &Backend{Endpoint: server.URL, Environment: "test", Writes: true, client: server.Client()}}
	}
	a := newApp()
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	d := Device{Owner: "it", RequireProof: true, Credential: iam.Credential{PublicKey: "test", KeyHash: "test"}}
	s.Devices["test"] = d
	s.Systems["desk"] = System{Code: "desk", Environment: "test"}
	m := Manifest{System: "desk", Tool: "submit", Service: "desk", Operation: "submit"}
	r := Release{Manifest: m, Status: "approved", ID: digest([]any{m, s.Systems["desk"], a.Backend.Fingerprint()})}
	s.Releases[r.ID] = r
	s.Active[r.key()] = r.ID
	policy := Policy{Environment: "test", MaxRisk: "R2"}
	s.PolicyID = digest(policy)
	s.Policies = map[string]PolicyVersion{s.PolicyID: {Rule: policy, Approved: true}}
	until := time.Now().Unix() + 600
	s.Grants["g"] = Subscription{Grant: Grant{Instance: "test", Account: "desk", Release: r.ID, Action: "both", Expires: until}, Status: "approved", Author: "author"}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	principal := Identity{ID: "test", Stamp: digest(d), Until: until}
	in := Input{Key: "unique", Title: "controlled"}
	first, e := a.call(ctx, principal, r.key(), in)
	if e != nil {
		t.Fatal(e)
	}
	var hash string
	if e = db.QueryRow(ctx, "SELECT digest FROM calls WHERE id=$1", first.ID).Scan(&hash); e != nil {
		t.Fatal(e)
	}
	if e = a.decide(ctx, Actor{"approver", "reviewer"}, decision{first.ID, hash, "approve", "reviewed"}); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "UPDATE calls SET due=now(),status='LEASED' WHERE id=$1", first.ID); e != nil {
		t.Fatal(e)
	}
	a.work(ctx)
	var status string
	if e = db.QueryRow(ctx, "SELECT status FROM calls WHERE id=$1", first.ID).Scan(&status); e != nil || status != "UNKNOWN" {
		t.Fatal(status, e)
	}
	a = newApp()
	replay, e := a.call(ctx, principal, r.key(), in)
	if e != nil || replay.ID != first.ID || replay.Status != "UNKNOWN" {
		t.Fatal(replay, e)
	}
	result, e := a.status(ctx, principal, first.ID)
	if e != nil || result.Status != "SUCCESS" || result.Receipt == 0 || count.Load() != 1 {
		t.Fatal(result, e, count.Load())
	}
	var n int
	if e = db.QueryRow(ctx, "SELECT count(*) FROM tickets").Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	// Simulate an obsolete fence trying to finish the recovered job.
	tag, e := db.Exec(ctx, "UPDATE calls SET status='FAILED' WHERE id=$1 AND fence=1 AND status='DISPATCHING'", first.ID)
	if e != nil || tag.RowsAffected() != 0 {
		t.Fatal("expired worker accepted")
	}
}
