package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/zone"
	"time"
)

// The gateway sends only the reviewed contract and caller arguments. The
// destination, credential and project always come from worker configuration.
type restTask struct {
	Binding   *AccountBinding `json:"binding,omitempty"`
	System    System
	Manifest  Manifest
	Arguments M
}

func bindingOf(p *restProfile) AccountBinding {
	if p.binding != nil {
		return *p.binding
	}
	return AccountBinding{}
}
func accountKey(system, account string) string { return "account/" + system + "/" + account }
func (a *App) accountProbe(ctx context.Context, system string, p *restProfile) error {
	active := func(c context.Context) bool {
		s, e := a.state(c)
		return e == nil && !s.Blocked[accountKey(system, p.Account)]
	}
	if !active(ctx) {
		return denied
	}
	if p.backend.Zone == a.Backend.Zone {
		member, e := a.resolve(ctx, p)
		if e != nil {
			return e
		}
		defer member.finish()
		return member.probe(ctx)
	}
	_, _, e := a.remoteREST(ctx, restTask{System: System{Code: system}}, p, "", iam.ID(), a.rest[system].fingerprint(), "probe", active)
	return e
}
func (a *App) routeREST(ctx context.Context, s State, r Release, account, who, id string, args M, mode string, check func(context.Context) bool) ([]M, int64, error) {
	p := a.member(s, r.System, account)
	if p == nil || !a.current(&s, r) || check == nil {
		return nil, 0, denied
	}
	if mode == "probe" {
		return nil, 0, a.accountProbe(ctx, r.System, p)
	}
	if p.backend.Zone == a.Backend.Zone {
		var authorize func(context.Context) bool
		if mode == "receipt" || r.System == "oa" || gitLabDeliverySystem(r.System) {
			authorize = check
		}
		return a.executeREST(ctx, p, r, account, who, id, args, mode == "receipt", authorize)
	}
	return a.remoteREST(ctx, restTask{System: s.Systems[r.System], Manifest: r.Manifest, Arguments: args}, p, who, id, r.ID, mode, check)
}
func (a *App) remoteREST(ctx context.Context, payload restTask, p *restProfile, who, id, revision, mode string, check func(context.Context) bool) ([]M, int64, error) {
	b, ok := a.Hub.Route(p.backend.Zone)
	if !ok || b.Environment != p.backend.Environment {
		return nil, 0, denied
	}
	payload.Binding = p.binding
	data, e := json.Marshal(payload)
	if e != nil {
		return nil, 0, invalid
	}
	t := zone.Task{Binding: b, Payload: data, ID: id, Revision: revision, Account: p.Account, Project: p.Project, Who: who, Operation: mode}
	res, e := a.Hub.Dispatch(ctx, t, func(c context.Context) bool {
		if mode != "probe" {
			next, err := a.state(c)
			if err != nil || next.Online[accountKey(payload.System.Code, p.Account)] != bindingOf(p) {
				return false
			}
		}
		return a.available(c) && check(c) && a.event(c, "worker", "worker.claim", id, M{"revision": revision, "zone": b.Zone, "operation": mode, "account": p.Account}) == nil
	})
	if errors.Is(e, zone.ErrOffline) {
		return nil, 0, unavailable
	}
	if errors.Is(e, zone.ErrRejected) {
		return nil, 0, denied
	}
	if e != nil || len(res.Items) != 0 {
		return nil, 0, downstream
	}
	if res.SourceChanged {
		if mode == "invoke" && isGitLabTestChange(Release{Manifest: payload.Manifest}) &&
			len(res.Records) == 0 && res.ReceiptID == 0 && !res.ReceiptNotApplied {
			return nil, 0, staleSource
		}
		return nil, 0, downstream
	}
	if res.ReceiptNotApplied {
		if mode == "receipt" && isOAProcessing(Release{Manifest: payload.Manifest}) &&
			len(res.Records) == 0 && res.ReceiptID == 0 {
			return nil, 0, oaReceiptNotApplied
		}
		return nil, 0, downstream
	}
	if mode == "probe" {
		return nil, 0, nil
	}
	if mode == "rotateCheck" {
		return nil, int64(res.CredentialVersion), nil
	}
	spec := payload.Manifest.Contract
	if !spec.ValidRecords(res.Records) || spec.Method == "GET" && res.ReceiptID != 0 || spec.Method != "GET" && (res.ReceiptID <= 0 || res.ReceiptID > 9007199254740991) {
		return nil, 0, downstream
	}
	if res.Records == nil {
		res.Records = []M{}
	}
	return res.Records, res.ReceiptID, nil
}

// ExecuteWorker runs a claimed lease only after checking local bindings.
func (a *App) ExecuteWorker(ctx context.Context, t zone.Task) (zone.Result, error) {
	if t.Operation == "mcp.receipt" || t.Operation == "mcp.inspect" || t.Operation == "mcp.invoke" {
		return a.executeMCP(ctx, t)
	}
	if len(t.Payload) == 0 {
		items, e := a.ExecuteTask(ctx, t)
		return zone.Result{Items: items}, e
	}
	var job restTask
	if t.Profile != a.WorkerProfile() || t.Zone != a.Backend.Zone || t.Environment != a.Backend.Environment || !time.Now().Before(t.Deadline) || ctx.Err() != nil || t.Title != "" || t.Page != 0 || decode(bytes.NewReader(t.Payload), &job) != nil {
		return zone.Result{}, denied
	}
	x, m := job.System, job.Manifest
	profile := a.rest[x.Code]
	p := profile.member(t.Account)
	if job.Binding != nil {
		if job.Binding.System != x.Code || job.Binding.Name != t.Account {
			return zone.Result{}, denied
		}
		p = profile.bind(*job.Binding)
	}
	if p == nil || p.Project != t.Project || p.backend.Zone != t.Zone {
		return zone.Result{}, denied
	}
	if t.Operation == "probe" || t.Operation == "rotateCheck" {
		if t.Revision != profile.fingerprint() || t.Who != "" || job.Arguments != nil || m.Contract != nil {
			return zone.Result{}, denied
		}
		if t.Operation == "rotateCheck" {
			n, e := a.latest(ctx, p)
			return zone.Result{CredentialVersion: n}, e
		}
		member, e := a.resolve(ctx, p)
		if e != nil {
			return zone.Result{}, e
		}
		defer member.finish()
		return zone.Result{}, member.probe(ctx)
	}
	if t.Operation != "invoke" && t.Operation != "receipt" || m.System != x.Code || m.Contract == nil || a.restRevision(m, x) == "" || digest([]any{m, x, profile.fingerprint(), t.Binding}) != t.Revision {
		return zone.Result{}, denied
	}
	revision := Release{Manifest: m, ID: t.Revision}
	rows, n, e := a.executeREST(ctx, p, revision, t.Account, t.Who, t.ID, job.Arguments, t.Operation == "receipt", nil)
	if e == staleSource && t.Operation == "invoke" && isGitLabTestChange(revision) {
		return zone.Result{SourceChanged: true}, nil
	}
	if e == oaReceiptNotApplied && t.Operation == "receipt" && isOAProcessing(revision) {
		return zone.Result{ReceiptNotApplied: true}, nil
	}
	return zone.Result{Records: rows, ReceiptID: n}, e
}
