package pilot

import (
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDBLease(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	a := &App{DB: db, Backend: &Backend{Environment: "test", Zone: "local", Writes: true}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("fixture")
	}
	var calls atomic.Int32
	const id = "apps/creds/reader/example"
	mockBao(t, a, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/apps/creds/reader":
			write(w, 200, M{"lease_id": id, "lease_duration": 120, "data": M{"key": iam.ID()}})
		case "/v1/sys/leases/revoke":
			if calls.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
		default:
			t.Error("path")
		}
	})
	a.bao.queue = nil
	key := t.TempDir() + "/key"
	if os.WriteFile(key, []byte(iam.ID()), 0600) != nil {
		t.Fatal("key")
	}
	t.Setenv("EAC_LEASE_MODE", "postgres")
	t.Setenv("EAC_LEASE_KEY_FILE", key)
	t.Setenv("EAC_LEASE_STRICT_SYNC", "true")
	if closeDB, err := a.ConfigureLeaseQueue(); err != unavailable {
		closeDB()
		t.Fatal("standalone database passed strict guard", err)
	}
	t.Setenv("EAC_LEASE_STRICT_SYNC", "false")
	closeQueue, e := a.ConfigureLeaseQueue()
	defer closeQueue()
	if e != nil {
		t.Fatal(e)
	}
	q := a.bao.database
	for range 3 {
		a.recordLeaseCycle(ctx, leaseCycle{failed: true, added: 1})
	}
	check := func(want int) {
		raw, e := a.alerts(ctx)
		var alerts map[string]int
		if e != nil || json.Unmarshal(raw, &alerts) != nil || alerts["leaseFailures"] != want {
			t.Fatal("alert", e, string(raw))
		}
	}
	check(1)
	raw, e := a.leaseHealth(ctx)
	if e != nil || !strings.Contains(string(raw), `"compensated": 3`) || strings.Contains(string(raw), id) {
		t.Fatal("metrics", e, string(raw))
	}
	a.recordLeaseCycle(ctx, leaseCycle{})
	check(0)
	p := a.rest["assets"].bind(AccountBinding{System: "assets", Name: "service", Auth: "bearer", Project: "ops", Version: "lease:reader"})
	m, e := a.resolve(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	var owner string
	if db.QueryRow(ctx, "SELECT owner FROM eac_lease WHERE position($1::bytea in payload)=0", []byte(id)).Scan(&owner) != nil {
		t.Fatal("journal")
	}
	a.sweepLeases(ctx)
	if calls.Load() != 0 {
		t.Fatal("live takeover")
	}
	m.finish()
	if q.finish(ctx, digest(id), owner, true) != conflict {
		t.Fatal("stale ack")
	}
	if _, e = db.Exec(ctx, "UPDATE eac_lease SET due=now()"); e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { a.bao.drainDB(ctx) })
	}
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	if n, e := a.bao.compensate(ctx, "apps/creds/reader/", []string{"a", "b", "a"}); e != nil || n != 2 {
		t.Fatal(n, e)
	}
	if n, e := a.bao.compensate(ctx, "apps/creds/reader/", []string{"a"}); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestStrictQueueMode(t *testing.T) {
	for _, mode := range []string{"", "file"} {
		t.Setenv("EAC_LEASE_MODE", mode)
		t.Setenv("EAC_LEASE_STRICT_SYNC", "true")
		if _, e := new(App).ConfigureLeaseQueue(); e != invalid {
			t.Fatal("strict queue silently fell back", mode)
		}
	}
}
