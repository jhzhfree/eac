package pilot

import (
	"context"
	"encoding/json"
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
	if r.MCP != nil {
		var model any
		var output any
		if f := a.sources[r.Source]; f != nil && f.Projection != nil && f.System == r.System {
			model = f.Projection
			output = f.Projection.OutputSchema()
		}
		return M{"risk": risk, "method": method, "path": r.Source, "input": r.MCP.MCPSchema(), "output": output, "mapping": model, "zone": s.Systems[r.System].Zone, "connectorRevision": r.Pin, "matchesConfiguration": a.current(&s, r), "previous": previous.Manifest, "candidate": r.Manifest, "revision": r.ID}
	}
	if r.Contract != nil {
		var fingerprint string
		if p := a.rest[r.System]; p != nil {
			fingerprint = p.fingerprint()
		}
		return M{"risk": risk, "method": r.Contract.Method, "path": r.Contract.Path, "input": r.Contract.InputSchema(), "output": r.Contract.OutputSchema(), "mapping": r.Contract.Inputs, "zone": s.Systems[r.System].Zone, "connectorRevision": fingerprint, "matchesConfiguration": a.current(&s, r), "previous": previous.Manifest, "candidate": r.Manifest, "revision": r.ID}
	}
	path := "/tickets"
	zoneName := s.Systems[r.System].Zone
	connector := a.Backend.Fingerprint()
	if b, ok := a.Hub.Route(zoneName); ok {
		connector = b.Profile
	}
	if r.Source != "" {
		path = r.Source
		connector = r.Pin
		if f := a.sources[r.Source]; f != nil {
			path = f.Origin + "/mcp/" + f.Service + "#" + f.Tool
		}
	}
	return M{"risk": risk, "method": method, "path": path, "input": schema(r.Operation),
		"output":  M{"ticketId": "int64", "title": "string", "project": "string", "requester": "string"},
		"mapping": M{"requester": "verified instance or delegate", "project": "approved account", "requestId": "invocationId"},
		"zone":    zoneName, "connectorRevision": connector, "matchesConfiguration": a.current(&s, r),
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
func (a *App) validate(ctx context.Context, u Actor, id string, data json.RawMessage) (M, error) {
	if u.Role != "author" && u.Role != "reviewer" {
		return nil, denied
	}
	s, e := a.state(ctx)
	if e != nil {
		return nil, unavailable
	}
	a.filter(&s, u)
	r, ok := s.Releases[id]
	in, err := r.parseInput(data)
	if err != nil {
		return nil, invalid
	}
	if !ok || !a.current(&s, r) || !r.accepts(in) {
		return nil, invalid
	}
	if r.MCP != nil {
		if a.event(ctx, u.ID, "validate", id, M{"mode": "mock", "schema": "passed"}) != nil {
			return nil, unavailable
		}
		return M{"mode": "mock", "schema": "passed", "example": in.args}, nil
	}
	if r.Contract != nil {
		mapped, _ := r.Contract.Bind(in.args)
		if a.event(ctx, u.ID, "validate", id, M{"mode": "mock", "schema": "passed"}) != nil {
			return nil, unavailable
		}
		return M{"mode": "mock", "schema": "passed", "example": mapped}, nil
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
	if c.Action == "batchReapprove" {
		if u.Role != "reviewer" {
			return denied
		}
		s, e := a.state(ctx)
		if e != nil {
			return unavailable
		}
		if c.Version != s.Version {
			return conflict
		}
		if _, e = a.apply(&s, u, c, time.Now()); e != nil {
			return e
		}
		cache := map[string]documentSnapshot{}
		checked := map[string]bool{}
		for _, id := range c.IDs {
			r := s.Releases[c.targetRevision(id)]
			if r.Remote != "" && !checked[r.ID] {
				if e = a.compareDocument(ctx, r, cache); e != nil {
					return e
				}
				checked[r.ID] = true
			}
		}
		return nil
	}
	if c.Action == "reapprove" {
		if u.Role != "reviewer" {
			return denied
		}
		s, e := a.state(ctx)
		if e != nil {
			return unavailable
		}
		g := s.Grants[c.ID]
		if c.Version != s.Version || g.Author == u.ID || g.Status != "pending" || c.Grant.Release != g.Release || !a.allowed(&s, u, c) || !a.canReapprove(&s, g, u, time.Now()) {
			return denied
		}
		if r := s.Releases[g.Release]; r.Remote != "" {
			return a.verifyDocument(ctx, r)
		}
		return nil
	}
	publishing := u.Role == "operator" && (c.Action == "activate" || c.Action == "canary")
	if !publishing && (c.Action != "approve" || u.Role != "reviewer") {
		return nil
	}
	s, e := a.state(ctx)
	if e != nil {
		return unavailable
	}
	if !a.allowed(&s, u, c) {
		return denied
	}
	if r := s.Releases[c.ID]; r.Remote != "" {
		if publishing && r.Status != "approved" || !publishing && (r.Status != "pending" || r.Author == u.ID) {
			return denied
		}
		if err := a.verifyDocument(ctx, r); err != nil {
			return err
		}
	}
	if publishing {
		r := s.Releases[c.ID]
		if r.Source == "" {
			return nil
		}
		if r.Status != "approved" || !a.current(&s, r) {
			return denied
		}
		return a.verifySource(ctx, r)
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
	if rel.Contract != nil {
		found := false
		for _, m := range a.members(s, rel.System) {
			if m.writes() && !s.Blocked[accountKey(rel.System, m.Account)] {
				found = true
				if _, _, e := a.routeREST(ctx, s, rel, m.Account, "", "", nil, "probe", func(c context.Context) bool { return a.available(c) }); e != nil {
					return e
				}
			}
		}
		if !found {
			return denied
		}
		return nil
	}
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
