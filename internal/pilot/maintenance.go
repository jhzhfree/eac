package pilot

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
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

// Database time and a fresh owner on every acquisition fence a stalled
// replica. No transaction or connection is held during the network probe.
func (a *App) claimRotation(ctx context.Context, id string) (string, error) {
	var owner string
	err := a.DB.QueryRow(ctx, `INSERT INTO eac_rotation(account,owner,until_at)
 VALUES($1,gen_random_uuid(),clock_timestamp()+interval '30 seconds')
 ON CONFLICT(account) DO UPDATE SET owner=excluded.owner,until_at=excluded.until_at
 WHERE eac_rotation.until_at<=clock_timestamp() RETURNING owner::text`, id).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", conflict
	}
	if err != nil {
		return "", unavailable
	}
	return owner, nil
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
	owner, e := a.claimRotation(ctx, id)
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	completed := false
	defer func() {
		if completed {
			return
		}
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		_, _ = a.DB.Exec(clean, "UPDATE eac_rotation SET until_at=clock_timestamp() WHERE account=$1 AND owner=$2::uuid", id, owner)
	}()
	if !active(ctx) {
		return conflict
	}
	var n int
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
		tag, err := a.DB.Exec(ctx, "UPDATE eac_rotation SET until_at=clock_timestamp()+interval '50 seconds' WHERE account=$1 AND owner=$2::uuid AND until_at>clock_timestamp()", id, owner)
		if err != nil {
			return unavailable
		}
		if tag.RowsAffected() != 1 {
			return conflict
		}
		completed = true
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
	tag, err := tx.Exec(ctx, "UPDATE eac_rotation SET until_at=clock_timestamp()+interval '50 seconds' WHERE account=$1 AND owner=$2::uuid AND until_at>clock_timestamp()", id, owner)
	if err != nil {
		return unavailable
	}
	if tag.RowsAffected() != 1 {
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
	completed = true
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
