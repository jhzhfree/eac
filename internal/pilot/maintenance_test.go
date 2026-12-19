package pilot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestRotationTakeover(t *testing.T) {
	db := isolatedDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var probes atomic.Int32
	started := make(chan struct{})
	resume := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if probes.Add(1) == 1 {
			close(started)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
		write(w, 200, M{})
	}))
	defer upstream.Close()
	defer cancel()
	newReplica := func() *App {
		a := &App{DB: db, Backend: &Backend{Zone: "local", Environment: "test", Writes: true}}
		if e := a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`); e != nil {
			t.Fatal(e)
		}
		a.rest["assets"].Endpoint = upstream.URL
		a.rest["assets"].backend.client = upstream.Client()
		mockBao(t, a, func(w http.ResponseWriter, r *http.Request) {
			write(w, 200, M{"data": M{"metadata": M{"version": 2}, "data": credentialDocument{System: "assets", Name: "service", Project: "ops", Auth: "bearer", Environment: "test", Zone: "local", Endpoint: upstream.URL, Secret: iam.ID()}}})
		})
		return a
	}
	first, second := newReplica(), newReplica()
	b := AccountBinding{System: "assets", Name: "service", Project: "ops", Auth: "bearer", Version: "bao:1", AutoRotate: true}
	id := accountKey(b.System, b.Name)
	s, e := first.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	s.Online = map[string]AccountBinding{id: b}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	result := make(chan error, 1)
	go func() { result <- first.rotateKV(ctx, id, b) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("probe timeout")
	}
	if e := second.rotateKV(ctx, id, b); e != conflict || probes.Load() != 1 {
		t.Fatal("duplicate probe", e)
	}
	if _, e = db.Exec(ctx, "UPDATE eac_rotation SET until_at=clock_timestamp()"); e != nil {
		t.Fatal(e)
	}
	// A replacement owner alone must fence the first writer, even when the
	// account binding has not yet changed.
	owner, e := second.claimRotation(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	close(resume)
	if e := <-result; e != conflict {
		t.Fatal("stale writer", e)
	}
	if _, e = first.claimRotation(ctx, id); e != conflict {
		t.Fatal("stale owner released replacement")
	}
	if _, e = db.Exec(ctx, "UPDATE eac_rotation SET until_at=clock_timestamp() WHERE owner=$1::uuid", owner); e != nil {
		t.Fatal(e)
	}
	if e = second.rotateKV(ctx, id, b); e != nil {
		t.Fatal(e)
	}
	s, e = first.state(ctx)
	var n int
	if e != nil || s.Online[id].Version != "bao:2" || len(s.Retired[id]) != 1 || probes.Load() != 2 || db.QueryRow(ctx, "SELECT count(*) FROM events WHERE action='account.autoRotate'").Scan(&n) != nil || n != 1 {
		t.Fatal("takeover")
	}
	if e = first.rotateKV(ctx, id, s.Online[id]); e != conflict {
		t.Fatal("cooldown", e)
	}
}
