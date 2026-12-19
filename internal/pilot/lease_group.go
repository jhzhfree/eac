package pilot

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type leaseGroup struct {
	root, replica string
	original      map[string]os.FileInfo
}

// OpenReplicaQueue enables takeover only on an explicitly provisioned shared
// root. A missing mount or replica directory must never create an empty queue.
func (a *App) OpenReplicaQueue(root, keyFile, replica string) error {
	if replica == "" && a.bao != nil && len(a.bao.cfg.Reconcile) > 0 {
		return invalid
	}
	if replica == "" {
		return a.OpenLeaseQueue(root, keyFile)
	}
	if a.bao == nil || !valid(replica) || !filepath.IsAbs(root) {
		return invalid
	}
	g := &leaseGroup{root: root, replica: replica}
	g.original = map[string]os.FileInfo{}
	if _, e := g.members(); e != nil {
		return e
	}
	if e := a.OpenLeaseQueue(filepath.Join(root, replica), keyFile); e != nil {
		return e
	}
	a.bao.group = g
	return nil
}

func (g *leaseGroup) members() ([]string, error) {
	st, e := os.Lstat(g.root)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, invalid
	}
	f, e := os.Open(g.root)
	if e != nil {
		return nil, unavailable
	}
	defer f.Close()
	entries, e := f.ReadDir(33)
	if e != nil && !errors.Is(e, io.EOF) || len(entries) > 32 {
		return nil, invalid
	}
	var names []string
	initial := len(g.original) == 0
	for _, v := range entries {
		if !valid(v.Name()) || !v.IsDir() {
			return nil, invalid
		}
		info, err := v.Info()
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, invalid
		}
		if initial {
			g.original[v.Name()] = info
		} else if old, ok := g.original[v.Name()]; ok && !os.SameFile(old, info) {
			return nil, invalid
		}
		names = append(names, v.Name())
	}
	for name := range g.original {
		if !slices.Contains(names, name) {
			return nil, invalid
		}
	}
	if !slices.Contains(names, g.replica) {
		return nil, invalid
	}
	return names, nil
}

func (a *App) sweepLeases(ctx context.Context) {
	b := a.bao
	var cycle leaseCycle
	defer func() { a.recordLeaseCycle(ctx, cycle) }()
	if b.database != nil {
		failed := b.drainDB(ctx)
		cycle = b.reconcile(ctx)
		cycle.failed = cycle.failed || failed
		return
	}
	b.retry(ctx)
	b.mu.Lock()
	cycle.failed = len(b.pending) > 0
	b.mu.Unlock()
	g := b.group
	if g == nil || ctx.Err() != nil {
		return
	}
	names, e := g.members()
	if e != nil {
		cycle.failed = true
		log.Print("credential.takeover.invalidGroup")
		return
	}
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		if name == g.replica {
			continue
		}
		if e := a.drainReplica(ctx, filepath.Join(g.root, name)); e != nil && e != queueBusy {
			cycle.failed = true
			log.Print("credential.takeover.failed")
		}
	}
	if len(b.cfg.Reconcile) > 0 {
		result := b.reconcile(ctx)
		cycle.failed = cycle.failed || result.failed
		cycle.added = result.added
	}
}

// Hold the original owner's lock through revocation and durable acknowledgement.
// Failed entries stay on the original volume so any subsequent owner can retry.
func (a *App) drainReplica(ctx context.Context, dir string) error {
	f, e := os.Open(dir)
	if e != nil {
		return unavailable
	}
	_, e = f.Readdirnames(1)
	f.Close()
	if errors.Is(e, io.EOF) {
		return nil
	}
	if e != nil {
		return unavailable
	}
	b := a.bao
	peer := &App{Backend: a.Backend, bao: &baoClient{cfg: b.cfg, backend: b.backend, slots: make(chan struct{}, cap(b.slots))}}
	if e = peer.loadQueue(dir, b.queue.codec.StorageKey); e != nil {
		return e
	}
	defer peer.bao.queue.dir.Close()
	n := len(peer.bao.pending)
	bounded, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	peer.bao.retry(bounded)
	log.Printf("credential.takeover recovered=%d remaining=%d", n-len(peer.bao.pending), len(peer.bao.pending))
	if len(peer.bao.pending) > 0 {
		return unavailable
	}
	return nil
}
