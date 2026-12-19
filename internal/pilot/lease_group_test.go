package pilot

import (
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
