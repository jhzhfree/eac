package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/zone"
)

type federationTask struct {
	ApprovalFence int64
	Alias, Route  string
	System        System
	Manifest      Manifest
	Arguments     M
}

// The shared fingerprint excludes the bearer. The worker profile additionally
// binds its credential, so rotating it requires a new route and revision.
func (f *Source) routeHash() string {
	public := *f
	public.Token = ""
	return digest(public)
}

func (f *Source) remote(ctx context.Context, job federationTask, id, who, rev, op string, check func(context.Context) bool) (zone.Result, error) {
	a := f.gateway
	b, ok := a.Hub.Route(f.Zone)
	if !ok || b.Environment != a.Backend.Environment {
		return zone.Result{}, denied
	}
	job.Alias, job.Route = f.alias, f.routeHash()
	data, err := json.Marshal(job)
	if err != nil {
		return zone.Result{}, invalid
	}
	t := zone.Task{Binding: b, Payload: data, ID: id, Revision: rev, Account: f.Account, Project: f.Project, Who: who, Operation: op}
	res, err := a.Hub.Dispatch(ctx, t, func(c context.Context) bool {
		return a.available(c) && check(c) && a.event(c, "worker", "worker.claim", id, M{"source": f.alias, "revision": rev, "zone": b.Zone, "operation": op, "account": f.Account}) == nil
	})
	switch err {
	case zone.ErrOffline:
		return zone.Result{}, unavailable
	case zone.ErrRejected:
		return zone.Result{}, unavailable
	case nil:
	default:
		return zone.Result{}, downstream
	}
	if res.Isolated {
		return zone.Result{}, denied
	}
	if len(res.Items) != 0 || res.CredentialVersion != 0 {
		return zone.Result{}, downstream
	}
	return res, nil
}

func (f *Source) inspectRemote(ctx context.Context) (M, error) {
	res, err := f.remote(ctx, federationTask{}, iam.ID(), "", f.routeHash(), "mcp.inspect", func(context.Context) bool { return true })
	if err != nil {
		return nil, err
	}
	var tool M
	if json.Unmarshal(res.MCP, &tool) != nil {
		return nil, downstream
	}
	pin, _ := tool["pin"].(string)
	desc, _ := tool["description"].(string)
	if len(pin) != 64 || desc == "" || len(desc) > 240 {
		return nil, downstream
	}
	return tool, nil
}

func (f *Source) routeRecords(ctx context.Context, x System, r Release, who, id string, args M, fence int64, check func(context.Context) bool) ([]M, int64, error) {
	if !check(ctx) {
		return nil, 0, unavailable
	}
	if f.gateway == nil {
		return f.callRecords(ctx, who, id, args, check)
	}
	res, err := f.remote(ctx, federationTask{ApprovalFence: fence, System: x, Manifest: r.Manifest, Arguments: args}, id, who, r.ID, "mcp.invoke", check)
	if err != nil {
		return nil, 0, err
	}
	if res.MCP != nil || (!f.Approval && res.ReceiptID != 0 || f.Approval && (res.ReceiptID <= 0 || res.ReceiptID > 9007199254740991)) || !f.Projection.ValidRecords(res.Records) {
		return nil, 0, downstream
	}
	if res.Records == nil {
		res.Records = []M{}
	}
	return res.Records, res.ReceiptID, nil
}

func (a *App) executeMCP(ctx context.Context, t zone.Task) (zone.Result, error) {
	var j federationTask
	if t.Profile != a.WorkerProfile() || t.Zone != a.Backend.Zone || t.Environment != a.Backend.Environment || !time.Now().Before(t.Deadline) || ctx.Err() != nil || t.Title != "" || t.Page != 0 || decode(bytes.NewReader(t.Payload), &j) != nil {
		return zone.Result{}, denied
	}
	f := a.sources[j.Alias]
	if f == nil || f.Projection == nil || f.gateway != nil || f.Zone != t.Zone || f.Account != t.Account || f.Project != t.Project || j.Route != f.routeHash() {
		return zone.Result{}, denied
	}
	if t.Operation == "mcp.inspect" {
		if t.Revision != j.Route || t.Who != "" || j.Arguments != nil {
			return zone.Result{}, denied
		}
		tool, err := f.discover(ctx)
		if err == denied {
			return zone.Result{Isolated: true}, nil
		}
		if err != nil {
			return zone.Result{}, err
		}
		raw, err := json.Marshal(tool)
		if err != nil || len(raw) > 30<<10 {
			return zone.Result{}, downstream
		}
		return zone.Result{MCP: raw}, nil
	}
	x, m := j.System, j.Manifest
	query := t.Operation == "mcp.receipt"
	if query && (!f.Approval || f.ReceiptTool == "" || j.Arguments != nil || j.ApprovalFence != 0) {
		return zone.Result{}, denied
	}
	if x.Zone != t.Zone || x.Environment != t.Environment || x.Code != f.System || m.System != x.Code || m.Source != j.Alias || m.Contract != nil || m.MCP == nil || m.Operation != f.operation() || !query && f.Approval != (j.ApprovalFence > 0) || f.Approval && !a.Backend.Writes || !valid(t.ID, t.Who) || digest([]any{m, x, j.Route, t.Binding}) != t.Revision || !query && !m.MCP.MCPArguments(j.Arguments) {
		return zone.Result{}, denied
	}
	obs, err := f.inspect(ctx)
	if err == denied || err == nil && (obs["pin"] != m.Pin || digest(obs["mcp"]) != digest(m.MCP)) {
		return zone.Result{Isolated: true}, nil
	}
	if err != nil {
		return zone.Result{}, err
	}
	if query {
		return f.workerReceipt(ctx, t)
	}
	rows, receipt, err := f.callRecords(ctx, t.Who, t.ID, j.Arguments, nil)
	if err == denied {
		return zone.Result{Isolated: true}, nil
	}
	return zone.Result{Records: rows, ReceiptID: receipt}, err
}
