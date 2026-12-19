package pilot

import (
	"context"
	"github.com/jhzhfree/eac/internal/iam"
	"slices"
	"strconv"
	"strings"
	"time"
)

func kvNumber(version string) int {
	if !baoVersion.MatchString(version) {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(version, "bao:"))
	return n
}
func (a *App) latest(ctx context.Context, p *restProfile) (int, error) {
	if a.bao == nil || p.binding == nil || !p.binding.AutoRotate || p.backend.Zone != a.Backend.Zone {
		return 0, denied
	}
	member, n, e := a.bao.kv(ctx, p, true)
	if e != nil {
		return 0, e
	}
	old := kvNumber(p.binding.Version)
	if n < old {
		return 0, denied
	}
	if n == old {
		return n, nil
	}
	return n, member.probe(ctx)
}
func canRotate(s State, id string, b AccountBinding) bool {
	_, pending := s.PendingAccounts[id]
	return b.AutoRotate && s.Online[id] == b && !s.Blocked[id] && !pending
}
func (a *App) rotateKV(ctx context.Context, id string, b AccountBinding) error {
	p := a.rest[b.System].bind(b)
	if p == nil || !b.AutoRotate || id != accountKey(b.System, b.Name) {
		return denied
	}
	active := func(c context.Context) bool { s, e := a.state(c); return e == nil && canRotate(s, id, b) }
	if !active(ctx) {
		return conflict
	}
	var n int
	var e error
	if p.backend.Zone == a.Backend.Zone {
		n, e = a.latest(ctx, p)
	} else {
		_, version, err := a.remoteREST(ctx, restTask{System: System{Code: b.System}}, p, "", iam.ID(), a.rest[b.System].fingerprint(), "rotateCheck", active)
		n, e = int(version), err
	}
	if e != nil {
		return e
	}
	if n == kvNumber(b.Version) {
		return nil
	}
	next := b
	next.Version = "bao:" + strconv.Itoa(n)
	if n < kvNumber(b.Version) || !next.valid() {
		return denied
	}
	// The probe can race a manual rotation, a block or another replica.
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return unavailable
	}
	defer tx.Rollback(ctx)
	var s State
	if tx.QueryRow(ctx, "SELECT data FROM control WHERE id=1 FOR UPDATE").Scan(&s) != nil {
		return unavailable
	}
	if !canRotate(s, id, b) || slices.Contains(s.Retired[id], next.Version) {
		return conflict
	}
	if s.Retired == nil {
		s.Retired = map[string][]string{}
	}
	s.Retired[id] = append(s.Retired[id], b.Version)
	s.Online[id] = next
	s.Version++
	if _, e = tx.Exec(ctx, "UPDATE control SET data=$1 WHERE id=1", s); e != nil {
		return unavailable
	}
	if _, e = tx.Exec(ctx, "INSERT INTO events(actor,action,target,detail) VALUES('gateway','account.autoRotate',$1,$2)", id, M{"previousVersion": b.Version, "accountVersion": next.Version, "version": s.Version}); e != nil || tx.Commit(ctx) != nil {
		return unavailable
	}
	return nil
}

// RunMaintenance scans opted-in accounts outside the request path.
func (a *App) RunMaintenance(ctx context.Context) {
	if len(a.rest) == 0 {
		return
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !a.available(ctx) {
			continue
		}
		s, e := a.state(ctx)
		if e != nil {
			continue
		}
		a.scanDocuments(ctx, s)
		for id, b := range s.Online {
			if ctx.Err() != nil {
				return
			}
			if canRotate(s, id, b) {
				if err := a.rotateKV(ctx, id, b); err != nil && err != conflict {
					_ = a.event(ctx, "gateway", "account.rotationFailed", id, M{"version": b.Version})
				}
			}
		}
	}
}
