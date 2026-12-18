package pilot

import (
	"context"
	"github.com/jhzhfree/eac/internal/ticket"
	"time"
)

// The pilot intentionally offers a finite set of operations, never an arbitrary URL executor.
func (a *App) review(s State, r Release) M {
	method, risk := "GET", "R0"
	if r.Operation != "list" {
		method, risk = "POST", "R1"
		if r.Operation == "submit" {
			risk = "R2"
		}
	}
	if r.Source != "" {
		method = "tools/call"
	}
	previous := s.Releases[s.Active[r.key()]]
	path := "/tickets"
	if r.Source != "" {
		path = r.Source
	}
	return M{"risk": risk, "method": method, "path": path, "input": schema(r.Operation),
		"output":            M{"ticketId": "int64", "title": "string", "project": "string", "requester": "string"},
		"mapping":           M{"requester": "verified instance or delegate", "project": "approved account", "requestId": "invocationId"},
		"connectorRevision": a.Backend.Fingerprint(), "matchesConfiguration": a.current(&s, r),
		"previous": previous.Manifest, "candidate": r.Manifest, "revision": r.ID}
}
func (a *App) portal(s State, id, delegate string) M {
	rows := M{}
	for key := range s.Active {
		rid := s.route(key, id)
		r := s.Releases[rid]
		if !s.live(r, id) || !a.current(&s, r) {
			continue
		}
		now := time.Now().Unix()
		_, _, _, discover := s.permit(id, key, "discover", delegate, now)
		_, _, _, invoke := s.permit(id, key, "invoke", delegate, now)
		status := "available"
		for _, sub := range s.Grants {
			if sub.Instance == id && sub.Release == rid && sub.Delegate == delegate && sub.Status == "pending" {
				status = "pending"
			}
		}
		if discover || invoke {
			status = "subscribed"
		}
		rows[rid] = M{"status": status, "discover": discover, "invoke": invoke}
	}
	return rows
}
func (a *App) validate(ctx context.Context, u Actor, id string, in Input) (M, error) {
	if u.Role != "author" && u.Role != "reviewer" {
		return nil, denied
	}
	s, e := a.state(ctx)
	if e != nil {
		return nil, unavailable
	}
	a.filter(&s, u)
	r, ok := s.Releases[id]
	if !ok || !a.current(&s, r) || !in.check(r.Operation) {
		return nil, invalid
	}
	sample := ticket.Item{ID: 1, Project: "sample", Requester: "sample", Title: "Sample ticket"}
	if r.Operation != "list" {
		sample.Title = in.Title
	}
	if a.event(ctx, u.ID, "validate", id, M{"mode": "mock", "schema": "passed"}) != nil {
		return nil, unavailable
	}
	return M{"mode": "mock", "schema": "passed", "example": []ticket.Item{sample}}, nil
}
func (a *App) checkWriteSupport(ctx context.Context, u Actor, c Command) error {
	if c.Action != "approve" || u.Role != "reviewer" {
		return nil
	}
	s, e := a.state(ctx)
	if e != nil {
		return unavailable
	}
	if !a.allowed(&s, u, c) {
		return denied
	}
	if r := s.Releases[c.ID]; r.Source != "" {
		if !a.current(&s, r) || r.Status != "pending" || r.Author == u.ID {
			return denied
		}
		return a.verifySource(ctx, r)
	} else if r.Operation == "list" {
		return nil
	} else if !a.current(&s, r) || r.Status != "pending" || r.Author == u.ID {
		return denied
	}
	rel := s.Releases[c.ID]
	found := false
	for name, acct := range a.Accounts {
		if !acct.Write {
			continue
		}
		found = true
		if _, e := a.routed(ctx, s, rel, name, "", "probe", "", Input{}, func(context.Context) bool { return true }); e != nil {
			return e
		}
	}
	if !found {
		return denied
	}
	return nil
}
