package pilot

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Each execution replica owns a private persistent directory. A lease is
// journaled before use. Only confirmed revocation allows removal.
type leaseQueue struct {
	dir       *os.File
	codec     *App
	namespace string
}
type leaseEntry struct {
	ID     string
	Expiry time.Time
}

// OpenLeaseQueue recovers unconfirmed leases before the process starts serving.
func (a *App) OpenLeaseQueue(dir, keyFile string) error {
	b := a.bao
	if b == nil {
		return nil
	}
	if dir == "" && len(b.cfg.Roles) == 0 {
		return nil
	}
	if !filepath.IsAbs(keyFile) || filepath.Clean(keyFile) == filepath.Clean(b.cfg.TokenFile) {
		return invalid
	}
	key, e := tokenFile(keyFile)
	if e != nil || len(key) < 32 || !filepath.IsAbs(dir) || b.queue != nil {
		return invalid
	}
	return a.loadQueue(dir, key)
}

var queueBusy = errors.New("lease queue owned")

func (a *App) loadQueue(dir, key string) error {
	b := a.bao
	root, e := os.Open(dir)
	if e != nil {
		return unavailable
	}
	ok := false
	defer func() {
		if !ok {
			root.Close()
		}
	}()
	st, e := root.Stat()
	if e != nil || syscall.Access(dir, 3) != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return unavailable
	}
	if e := syscall.Flock(int(root.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		if errors.Is(e, syscall.EWOULDBLOCK) {
			return queueBusy
		}
		return unavailable
	}
	q := &leaseQueue{root, &App{StorageKey: key}, digest([]string{"lease-v1", b.cfg.Endpoint, a.Backend.Zone, a.Backend.Environment})}
	entries, e := root.ReadDir(cap(b.slots) + 1)
	if e != nil && !errors.Is(e, io.EOF) || len(entries) > cap(b.slots) {
		return unavailable
	}
	recovered := map[string]time.Time{}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".lease") || !keyVersion.MatchString(strings.TrimSuffix(name, ".lease")) {
			return invalid
		}
		f, e := os.Open(filepath.Join(dir, name))
		if e != nil {
			return unavailable
		}
		blob, e := io.ReadAll(io.LimitReader(f, 8193))
		f.Close()
		var item leaseEntry
		if e != nil || len(blob) > 8192 || q.codec.open(q.namespace+name, blob, &item) != nil || digest(item.ID)+".lease" != name || item.ID == "" || item.Expiry.IsZero() {
			return invalid
		}
		recovered[item.ID] = item.Expiry
	}

	for range recovered {
		b.slots <- struct{}{}
	}
	b.queue = q
	b.pending = recovered
	ok = true
	return nil
}

func (q *leaseQueue) attached() bool {
	dir, e := q.dir.Stat()
	if e != nil {
		return false
	}
	current, e := os.Lstat(q.dir.Name())
	return e == nil && current.IsDir() && current.Mode().Perm()&0077 == 0 && os.SameFile(dir, current)
}
func (q *leaseQueue) store(id string, expiry time.Time) error {
	if !q.attached() {
		return unavailable
	}
	name := digest(id) + ".lease"
	blob, e := q.codec.seal(q.namespace+name, leaseEntry{id, expiry})
	if e != nil {
		return e
	}
	f, e := os.OpenFile(filepath.Join(q.dir.Name(), name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return unavailable
	}
	_, e = f.Write(blob)
	if e == nil {
		e = f.Sync()
	}
	if f.Close() != nil || e != nil || q.dir.Sync() != nil {
		return unavailable
	}
	return nil
}
func (q *leaseQueue) ack(id string) bool {
	if !q.attached() {
		return false
	}
	e := os.Remove(filepath.Join(q.dir.Name(), digest(id)+".lease"))
	return (e == nil || errors.Is(e, os.ErrNotExist)) && q.dir.Sync() == nil
}
func (b *baoClient) deferLease(id string, expiry time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, dup := b.pending[id]; dup {
		<-b.slots
	}
	b.pending[id] = expiry
	log.Print("credential.revoke.pending")
}
