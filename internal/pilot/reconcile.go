package pilot

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var noInventory = errors.New("no lease inventory")
var leaseSuffix = regexp.MustCompile("^[a-zA-Z0-9_-]{1,256}$")

// Issuers take a shared lock from before the provider GET through fsync.
// The exclusive scan is local only. Never hold it across a network request.
func (g *leaseGroup) lock(ctx context.Context, exclusive bool) (*os.File, error) {
	f, e := os.Open(g.root)
	if e != nil {
		return nil, unavailable
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	for {
		e = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if e == nil {
			return f, nil
		}
		if !errors.Is(e, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, unavailable
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Only explicitly dedicated roles are eligible. LIST results are opaque
// suffixes, never URLs. A failed inventory is not evidence of revocation.
func (b *baoClient) reconcile(ctx context.Context) (cycle leaseCycle) {
	for _, role := range b.cfg.Reconcile {
		if ctx.Err() != nil {
			return
		}
		prefix := b.cfg.Roles[role].Mount + "/creds/" + role + "/"
		var result struct{ Data struct{ Keys []string } }
		err := b.call(ctx, "LIST", "sys/leases/lookup/"+prefix, nil, &result)
		if err == noInventory {
			continue
		}
		if err != nil || result.Data.Keys == nil || len(result.Data.Keys) > 8192 {
			cycle.failed = true
			log.Print("credential.inventory.unavailable")
			continue
		}
		n, err := b.compensate(ctx, prefix, result.Data.Keys)
		if err != nil {
			cycle.failed = true
			log.Print("credential.inventory.incomplete")
		}
		cycle.added += n
		if n > 0 {
			log.Printf("credential.compensation.queued count=%d", n)
		}
	}
	return cycle
}

func (b *baoClient) compensate(ctx context.Context, prefix string, keys []string) (int, error) {
	for _, key := range keys {
		if !leaseSuffix.MatchString(key) {
			return 0, invalid
		}
	}
	if len(keys) == 0 {
		return 0, nil
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if b.database != nil {
		return b.database.compensate(bounded, prefix, keys)
	}
	lock, e := b.group.lock(bounded, true)
	if e != nil {
		return 0, e
	}
	defer lock.Close()
	dirs, e := b.group.members()
	if e != nil {
		return 0, e
	}
	known := map[string]bool{}
	for _, dir := range dirs {
		entries, e := os.ReadDir(filepath.Join(b.group.root, dir))
		if e != nil || len(entries) > cap(b.slots) {
			return 0, unavailable
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".lease" || !keyVersion.MatchString(strings.TrimSuffix(entry.Name(), ".lease")) {
				return 0, invalid
			}
			known[entry.Name()] = true
		}
	}
	n := 0
	for _, key := range keys {
		id := prefix + key
		file := digest(id) + ".lease"
		if known[file] {
			continue
		}
		if n == 8 || bounded.Err() != nil {
			return n, unavailable
		}
		select {
		case b.slots <- struct{}{}:
		default:
			return n, unavailable
		}
		expiry := time.Now().Add(24 * time.Hour)
		if e = b.queue.store(id, expiry); e != nil {
			<-b.slots
			return n, e
		}
		b.deferLease(id, expiry)
		known[file] = true
		n++
	}
	return n, nil
}
