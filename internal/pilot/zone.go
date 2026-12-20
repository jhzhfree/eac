package pilot

import (
	"context"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/jhzhfree/eac/internal/zone"
	"time"
)

// WorkerProfile pins the connector and allowed account mappings without any bearer secrets.
func (a *App) WorkerProfile() string {
	profiles := M{}
	for alias, f := range a.sources {
		profiles["/mcp/"+alias] = f.binding()
	}
	for name, x := range a.Accounts {
		profiles[name] = M{"project": x.Project, "write": x.Write}
	}
	if a.bao != nil {
		profiles["/bao"] = digest(a.bao.cfg)
	}
	if len(a.rest) > 0 {
		connectors := M{}
		for sys, p := range a.rest {
			connectors[sys] = p.fingerprint()
		}
		return digest([]any{a.Backend.Fingerprint(), profiles, connectors})
	}
	return digest([]any{a.Backend.Fingerprint(), profiles})
}

// ExecuteTask dispatches only typed, verified operations to the locally configured backend.
func (a *App) ExecuteTask(ctx context.Context, t zone.Task) ([]ticket.Item, error) {
	x, ok := a.Accounts[t.Account]
	if !ok || x.Project != t.Project || a.Backend.Zone != t.Zone || a.Backend.Environment != t.Environment || t.Profile != a.WorkerProfile() || !time.Now().Before(t.Deadline) || ctx.Err() != nil {
		return nil, denied
	}
	in := Input{Title: t.Title, Page: t.Page}
	id := t.ID
	switch t.Operation {
	case "probe", "receipt":
		if t.Title != "" || t.Page != 0 {
			return nil, invalid
		}
	case "list":
		id = ""
		if !in.check("list") {
			return nil, invalid
		}
	case "submit", "create":
		in.Key = t.ID
		if !in.check(t.Operation) {
			return nil, invalid
		}
	default:
		return nil, invalid
	}
	if t.Operation != "probe" && !valid(t.Who) {
		return nil, invalid
	}
	return a.send(ctx, t.Account, t.Who, t.Operation, id, in)
}
func (a *App) validZone(x System) bool {
	if x.Zone == a.Backend.Zone {
		return true
	}
	b, ok := a.Hub.Route(x.Zone)
	return ok && b.Environment == x.Environment
}
func (a *App) routed(ctx context.Context, s State, r Release, account, who, op, id string, in Input, check func(context.Context) bool) ([]ticket.Item, error) {
	system := s.Systems[r.System]
	if system.Zone == a.Backend.Zone {
		if op == "list" {
			id = ""
		}
		return a.send(ctx, account, who, op, id, in)
	}
	b, ok := a.Hub.Route(system.Zone)
	if !ok || b.Environment != system.Environment || !a.current(&s, r) || account == a.OAuth.Account {
		return nil, denied
	}
	if id == "" {
		id = iam.ID()
	}
	t := zone.Task{Binding: b, ID: id, Revision: r.ID, Account: account, Project: a.Accounts[account].Project, Who: who, Operation: op, Title: in.Title, Page: in.Page}
	items, e := a.Hub.Execute(ctx, t, func(c context.Context) bool {
		return a.available(c) && check(c) && a.event(c, "worker", "worker.claim", id, M{"zone": b.Zone, "tenant": b.Tenant, "revision": r.ID, "operation": op}) == nil
	})
	if e == zone.ErrOffline {
		a.event(ctx, "worker", "worker.offline", id, M{"zone": b.Zone, "revision": r.ID})
		return nil, unavailable
	}
	if e == zone.ErrRejected {
		return nil, denied
	}
	if e != nil || len(items) > 10 || op != "probe" && op != "list" && len(items) != 1 {
		return nil, downstream
	}
	for _, x := range items {
		if x.Project != t.Project || x.Requester != who || x.ID <= 0 || !ticket.ValidTitle(x.Title) {
			return nil, downstream
		}
	}
	return items, nil
}

func (a *App) stillAllowed(ctx context.Context, p Identity, r Release, gid, policy string) bool {
	s, e := a.state(ctx)
	if e != nil || s.PolicyID != policy || !p.valid(s) {
		return false
	}
	now, g, _, ok := s.permit(p.ID, r.key(), "invoke", p.Delegate, time.Now().Unix())
	d := s.Devices[p.ID]
	return ok && now.ID == r.ID && g == gid && a.current(&s, r) &&
		a.octopOAActive(ctx, p, d) == nil && a.qwenPawActive(ctx, p, d, r) == nil
}
