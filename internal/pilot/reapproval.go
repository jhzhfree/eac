package pilot

import (
	"context"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jhzhfree/eac/internal/iam"
)

// Snapshot only the affected routing key, before activate clears its canaries.
type oldRoutes struct {
	primary  string
	canaries map[string]string
}

func captureRoutes(s State, c Command) *oldRoutes {
	if c.Action != "activate" && c.Action != "canary" {
		return nil
	}
	r := s.Releases[c.ID]
	if r.Contract == nil {
		return nil
	}
	return &oldRoutes{s.Active[r.key()], maps.Clone(s.Canaries[r.key()])}
}
func (o *oldRoutes) forInstance(instance string) string {
	if id := o.canaries[instance]; id != "" {
		return id
	}
	return o.primary
}

// Route changes invalidate the previous grant even on rollback. A fresh ID
// keeps old queued requests separate from the new approval.
func (a *App) transition(ctx context.Context, tx pgx.Tx, s *State, c Command, prior *oldRoutes, now time.Time) (int, error) {
	next := s.Releases[c.ID]
	groups := map[string]audience{}
	add := func(id string) {
		if id != "" && id != next.ID && s.Releases[id].Contract != nil && groups[id] == nil {
			groups[id] = audience{}
		}
	}
	if c.Action == "canary" {
		add(prior.forInstance(c.Grant.Instance))
	} else {
		add(prior.primary)
		for _, id := range prior.canaries {
			add(id)
		}
	}
	if len(groups) == 0 {
		return 0, nil
	}
	type subject struct{ release, instance, delegate string }
	deniedSubjects := map[subject]bool{}
	for _, g := range s.Grants {
		if g.Deny && g.Status == "approved" && g.Expires > now.Unix() {
			deniedSubjects[subject{g.Release, g.Instance, g.Delegate}] = true
		}
	}
	additions := map[string]Subscription{}
	for id, g := range s.Grants {
		to := groups[g.Release]
		if to == nil || g.Release != prior.forInstance(g.Instance) || s.route(next.key(), g.Instance) != next.ID || g.Expires <= now.Unix() || g.Status != "approved" && g.Status != "pending" {
			continue
		}
		to.add(g)
		if g.Deny {
			continue
		}
		old := s.Releases[g.Release]
		g.Vote = nil
		g.Status = "superseded"
		s.Grants[id] = g
		if deniedSubjects[subject{g.Release, g.Instance, g.Delegate}] || deniedSubjects[subject{next.ID, g.Instance, g.Delegate}] || old.Operation != next.Operation || old.System != next.System || old.key() != next.key() {
			continue
		}
		g.ReviewOf = id
		g.Release = next.ID
		g.Status = "pending"
		additions[iam.ID()] = g
	}
	maps.Copy(s.Grants, additions)
	for id, to := range groups {
		old := s.Releases[id]
		report := assess(*s, old, next.Contract, "candidate")
		if e := a.notifyContract(ctx, tx, old, next.ID, c.Action, report.Risk, to); e != nil {
			return 0, unavailable
		}
	}
	return len(additions), nil
}

func (a *App) canReapprove(s *State, g Subscription, u Actor, now time.Time) bool {
	prior := s.Grants[g.ReviewOf]
	base, next := s.Releases[prior.Release], s.Releases[g.Release]
	if prior.Status != "superseded" || prior.Author != g.Author || g.Deny || g.Expires <= now.Unix() || next.Author == u.ID || next.Contract == nil || base.Contract == nil || base.System != next.System || base.key() != next.key() || base.Operation != next.Operation || !a.current(s, next) || !s.live(next, g.Instance) {
		return false
	}
	expected := prior.Grant
	expected.Release = next.ID
	if expected != g.Grant {
		return false
	}
	d := s.Devices[g.Instance]
	p := a.member(*s, next.System, g.Account)
	if !d.ready() || s.Blocked["device/"+g.Instance] || p == nil || p.Disabled || s.Blocked[accountKey(next.System, g.Account)] || next.Operation != "list" && !p.writes() || next.Operation == "submit" && !d.RequireProof || !s.policyAllows(d, next, g.Grant) {
		return false
	}
	for _, other := range s.Grants {
		if other.Instance != g.Instance || other.Delegate != g.Delegate || other.Status != "approved" || other.Expires <= now.Unix() {
			continue
		}
		if other.Deny && (other.Release == base.ID || other.Release == next.ID) {
			return false
		}
		if other.Release == next.ID && (other.Account != g.Account || other.Action == g.Action || other.Action == "both" || g.Action == "both") {
			return false
		}
	}
	return true
}
func (s *State) revokeSuccessors(id string) {
	children := map[string][]string{}
	for key, g := range s.Grants {
		if g.ReviewOf != "" {
			children[g.ReviewOf] = append(children[g.ReviewOf], key)
		}
	}
	todo := children[id]
	for len(todo) > 0 {
		child := todo[0]
		todo = todo[1:]
		g := s.Grants[child]
		if g.Status == "revoked" {
			continue
		}
		g.Status = "revoked"
		s.Grants[child] = g
		todo = append(todo, children[child]...)
	}
}

func (c Command) targetRevision(id string) string {
	if c.Targets == nil {
		return c.ID
	}
	return c.Targets[id]
}

// Pin each subscription to an explicit revision. Evaluate on a copy so conflicts
// between selected grants are detected before any approval is published.
func (a *App) batch(s *State, u Actor, c Command, now time.Time) (M, error) {
	if len(c.IDs) == 0 || len(c.IDs) > 50 || c.Targets != nil && (c.ID != "" || len(c.Targets) != len(c.IDs)) {
		return nil, invalid
	}
	copyState := *s
	copyState.Grants = maps.Clone(s.Grants)
	action := "reapprove"
	if c.Action == "batchRefuse" {
		action = "refuse"
	}
	seen := map[string]bool{}
	revisions := map[string]bool{}
	for _, id := range c.IDs {
		if id == "" || seen[id] {
			return nil, invalid
		}
		seen[id] = true
		rev := c.targetRevision(id)
		revisions[rev] = true
		if rev == "" || len(revisions) > 8 || s.Releases[rev].Contract == nil {
			return nil, invalid
		}
		g := s.Grants[id]
		if g.ReviewOf == "" || g.Status != "pending" || g.Release != rev {
			return nil, denied
		}
		if _, e := a.applyOne(&copyState, u, Command{ID: id, Action: action, Reason: c.Reason, Grant: Grant{Release: rev}}, now); e != nil {
			return nil, e
		}
	}
	if c.Targets != nil && len(revisions) < 2 {
		return nil, invalid
	}
	s.Grants = copyState.Grants
	return M{"id": c.ID, "count": len(c.IDs)}, nil
}
