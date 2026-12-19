package pilot

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
)

func leaseReplicas(t *testing.T, handler http.HandlerFunc) []*App {
	t.Helper()
	a := &App{Backend: &Backend{Environment: "test", Zone: "local", Writes: true}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("profile")
	}
	mockBao(t, a, handler)
	root, key := t.TempDir(), t.TempDir()+"/queue.key"
	if os.Chmod(root, 0700) != nil || os.WriteFile(key, []byte(iam.ID()), 0600) != nil {
		t.Fatal("fixture")
	}
	var replicas []*App
	for _, name := range []string{"a", "b", "c"} {
		if os.Mkdir(filepath.Join(root, name), 0700) != nil {
			t.Fatal("fixture")
		}
		r := &App{Backend: a.Backend, rest: a.rest, bao: &baoClient{cfg: a.bao.cfg, backend: a.bao.backend, slots: make(chan struct{}, 128)}}
		if err := r.OpenReplicaQueue(root, key, name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.bao.queue.dir.Close() })
		replicas = append(replicas, r)
	}
	return replicas
}

func TestLeaseGroup(t *testing.T) {
	var count atomic.Int32
	replicas := leaseReplicas(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sys/leases/revoke" {
			t.Error("unexpected call")
		}
		if count.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})
	q := replicas[0].bao.queue
	if e := q.store("apps/creds/reader/example", time.Now().Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	replicas[1].sweepLeases(t.Context())
	if count.Load() != 0 {
		t.Fatal("revoked active peer")
	}
	q.dir.Close()
	replicas[1].sweepLeases(t.Context())
	if files, e := os.ReadDir(q.dir.Name()); e != nil || len(files) != 1 {
		t.Fatal("lost failed revocation")
	}
	var wg sync.WaitGroup
	for _, replica := range replicas[1:] {
		wg.Go(func() { replica.sweepLeases(t.Context()) })
	}
	wg.Wait()
	if files, e := os.ReadDir(q.dir.Name()); e != nil || len(files) != 0 || count.Load() != 2 {
		t.Fatal("duplicate or missing takeover")
	}
}

func TestLeaseInventory(t *testing.T) {
	var revokes atomic.Int32
	replicas := leaseReplicas(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sys/leases/lookup/apps/creds/reader/":
			if r.Method != "LIST" {
				t.Error("expected LIST")
			}
			write(w, 200, M{"data": M{"keys": []string{"orphan", "active", "orphan"}}})
		case "/v1/sys/leases/revoke":
			var body M
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["lease_id"] != "apps/creds/reader/orphan" {
				t.Error("wrong lease")
			}
			revokes.Add(1)
			w.WriteHeader(204)
		default:
			t.Error("unconfigured role")
		}
	})
	b := replicas[1].bao
	b.cfg.Reconcile = []string{"reader"}
	prefix := "apps/creds/reader/"
	ctx := t.Context()
	issuer, e := replicas[0].bao.group.lock(ctx, false)
	if e != nil {
		t.Fatal(e)
	}
	paused, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if n, e := b.compensate(paused, prefix, []string{"active"}); e == nil || n != 0 {
		t.Fatal("raced issuance")
	}
	if e := replicas[0].bao.queue.store(prefix+"active", time.Now().Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	issuer.Close()
	if n, e := b.compensate(ctx, prefix, []string{"valid", "../other"}); e == nil || n != 0 {
		t.Fatal("invalid suffix")
	}
	b.reconcile(ctx)
	replicas[2].bao.cfg.Reconcile = []string{"reader"}
	replicas[2].bao.reconcile(ctx)
	if len(b.pending) != 1 || len(replicas[2].bao.pending) != 0 {
		t.Fatal("duplicate compensation")
	}
	b.retry(ctx)
	if revokes.Load() != 1 || len(b.slots) != 0 {
		t.Fatal("missing compensation")
	}
}

func TestLeaseVolumeReplacement(t *testing.T) {
	replicas := leaseReplicas(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unsafe remote operation") })
	old := replicas[0].bao.queue
	b := replicas[2].bao
	path := old.dir.Name()
	if e := os.Rename(path, t.TempDir()+"/detached"); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(path, 0700); e != nil {
		t.Fatal(e)
	}
	if old.attached() || old.store("test", time.Now()) == nil || old.ack("test") {
		t.Fatal("used replacement queue")
	}
	if n, e := b.compensate(t.Context(), "apps/creds/reader/", []string{"active"}); e == nil || n != 0 {
		t.Fatal("misclassified inaccessible journal")
	}
}
