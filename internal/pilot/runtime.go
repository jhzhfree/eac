package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/redis/go-redis/v9"
	"time"
)

type Identity struct {
	ID, Delegate, Stamp string
	Until               int64
}

func (p Identity) valid(s State) bool {
	d := s.Devices[p.ID]
	return p.Until > time.Now().Unix() && d.ready() && !s.Blocked["device/"+p.ID] && p.Stamp == digest(d)
}

type Result struct {
	Records   *[]M          `json:"records,omitempty"`
	ReceiptID int64         `json:"receiptId,omitempty"`
	Ref       string        `json:"resultRef,omitempty"`
	ID        string        `json:"invocationId"`
	Status    string        `json:"status"`
	Receipt   int64         `json:"ticketId,omitempty"`
	Items     []ticket.Item `json:"items,omitempty"`
}

var mismatch = errors.New("IDEMPOTENCY_CONFLICT")

func (a *App) event(ctx context.Context, actor, action, target string, info M) error {
	_, err := a.DB.Exec(ctx, "INSERT INTO events(actor,action,target,detail) VALUES($1,$2,$3,$4)", actor, action, target, info)
	return err
}
func (a *App) call(ctx context.Context, p Identity, key string, in Input) (Result, error) {
	var out Result
	s, e := a.runtimeState(ctx)
	if e != nil {
		return out, unavailable
	}
	return a.callSnapshot(ctx, s, p, key, in)
}
func (a *App) callSnapshot(ctx context.Context, s State, p Identity, key string, in Input) (Result, error) {
	var out Result
	var e error
	r, gid, g, ok := s.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
	if !ok || !p.valid(s) || !a.current(&s, r) {
		return out, denied
	}
	if !r.accepts(in) || (r.Contract != nil || r.MCP != nil) && r.Operation != "submit" && ctx.Value(asyncKey{}) == true {
		return out, invalid
	}
	if e = a.admit(ctx, p.ID, key, r.Operation == "list" && ctx.Value(asyncKey{}) != true); e != nil {
		return out, e
	}
	who := p.ID
	if p.Delegate != "" {
		who = p.Delegate
	}
	hash := digest([]any{in, p.Delegate, g.Account, r.ID})
	if r.Contract != nil || r.MCP != nil {
		hash = digest([]any{hash, in.args})
	}
	if r.Operation == "submit" || r.Operation == "list" && ctx.Value(asyncKey{}) == true {
		return a.enqueue(ctx, p, s, r, gid, in, hash)
	}
	id := iam.ID()
	var stored string
	// An accepted call survives disconnects. On duplicate only return the original receipt.
	info := M{"platform": s.Devices[p.ID].Platform, "app": s.Devices[p.ID].App, "policy": s.PolicyID, "key": key, "revision": r.ID, "grant": gid, "delegate": p.Delegate, "account": g.Account, "traceId": id}
	e = a.DB.QueryRow(ctx, `WITH reserved AS (
 INSERT INTO calls(id,instance,tool,revision,grant_id,request_key,digest,status)
 VALUES($1,$2,$3,$4,$5,$6,$7,'RUNNING') ON CONFLICT(instance,tool,request_key) DO UPDATE SET digest=calls.digest
 RETURNING id,digest,status,receipt
 ), recorded AS (
 INSERT INTO events(actor,action,target,detail) SELECT $2,'authorized',id,$8::jsonb FROM reserved WHERE id=$1
 ) SELECT id,digest,status,coalesce(receipt,0) FROM reserved`, id, p.ID, key, r.ID, gid, emptyRandom(in.Key), hash, info).Scan(&out.ID, &stored, &out.Status, &out.Receipt)
	if e != nil {
		return Result{}, unavailable
	}
	if stored != hash {
		return Result{}, mismatch
	}
	if out.ID != id {
		if r.Contract != nil {
			out.ReceiptID, out.Receipt = out.Receipt, 0
		}
		return out, nil
	}
	out.Status = "DENIED"
	e = a.dispatch(ctx, p, key, gid, g, r, who, in, &out, 0, s.PolicyID)
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	info["status"] = out.Status
	if r.Contract != nil || r.MCP != nil {
		info["receiptId"] = out.ReceiptID
	} else {
		info["ticketId"] = out.Receipt
	}
	tag, err := a.DB.Exec(final, `WITH finished AS (
 UPDATE calls SET status=$1,receipt=$2 WHERE id=$3 AND status='RUNNING' RETURNING id
 ) INSERT INTO events(actor,action,target,detail) SELECT $4,'result',id,$5::jsonb FROM finished`, out.Status, out.Receipt+out.ReceiptID, id, p.ID, info)
	if err != nil || tag.RowsAffected() != 1 {
		return Result{}, unavailable
	}
	return out, e
}
func emptyRandom(k string) string {
	if k == "" {
		return iam.ID()
	}
	return k
}
func (a *App) dispatch(ctx context.Context, p Identity, key, gid string, g Grant, r Release, who string, in Input, out *Result, fence int64, policy string) error {
	if err := a.slots.acquire(ctx, p.ID, key, r.Operation == "list" && fence == 0); err != nil {
		return err
	}
	defer a.slots.release(p.ID, key)
	// Recheck the issuer, circuit and recovery fence after any queue delay.
	if !a.issuerAvailable(ctx) {
		return unavailable
	}
	circuit := "failures"
	if r.Contract != nil {
		circuit += ":rest:" + r.System
	}
	failures, err := a.Cache.Get(ctx, circuit).Int()
	if (err != nil && !errors.Is(err, redis.Nil)) || failures >= 5 {
		return unavailable
	}
	s, err := a.runtimeState(ctx)
	if err != nil {
		return unavailable
	}
	latest, current, _, ok := s.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
	if !ok || s.PolicyID != policy || latest.ID != r.ID || !a.current(&s, r) || gid != current || !p.valid(s) {
		return denied
	}
	check := func(c context.Context) bool {
		if fence != 0 {
			var live bool
			if a.DB.QueryRow(c, "SELECT status='DISPATCHING' AND fence=$2 AND expires>now() AND due>now() FROM calls WHERE id=$1", out.ID, fence).Scan(&live) != nil || !live {
				return false
			}
		}
		return a.stillAllowed(c, p, r, gid, policy)
	}
	if r.Contract != nil {
		if r.Operation == "submit" && (fence == 0 || !check(ctx)) {
			return denied
		}
		rows, receipt, e := a.routeREST(ctx, s, r, g.Account, who, out.ID, in.args, "invoke", check)
		if e != nil {
			if e == unavailable || e == denied {
				return e
			}
			out.Status = "FAILED"
			if e == downstream {
				a.Cache.Incr(ctx, circuit)
				a.Cache.Expire(ctx, circuit, 15*time.Second)
			}
			if e == downstream && r.Operation != "list" {
				out.Status = "UNKNOWN"
				return nil
			}
			return e
		}
		out.Status = "SUCCESS"
		if failures > 0 {
			a.Cache.Del(ctx, circuit)
		}
		out.ReceiptID = receipt
		out.Records = &rows
		return nil
	}
	if r.Source != "" {
		f := a.sources[r.Source]
		if f == nil || g.Account != f.Account {
			return denied
		}
		if e := a.verifySource(ctx, r); e != nil {
			return e
		}
		next, e := a.runtimeState(ctx)
		if e != nil {
			return unavailable
		}
		latest, grant, _, ok := next.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
		if !ok || next.PolicyID != policy || latest.ID != r.ID || grant != gid || !p.valid(next) {
			return denied
		}
		if r.MCP != nil {
			rows, err := f.readRecords(ctx, who, in.args)
			if err == denied {
				return a.quarantine(ctx, r)
			}
			if err != nil {
				out.Status = "FAILED"
				return err
			}
			out.Records = &rows
			out.Status = "SUCCESS"
			return nil
		}
		items, e := f.readTickets(ctx, who, a.Accounts[g.Account].Project, in)
		if e == denied {
			return a.quarantine(ctx, r)
		}
		if e != nil {
			out.Status = "FAILED"
			return e
		}
		out.Items = items
		out.Status = "SUCCESS"
		return nil
	}
	requestID := out.ID

	items, e := a.routed(ctx, s, r, g.Account, who, r.Operation, requestID, in, check)
	// A single read retry must re-check both credential and grant after the first attempt.
	if e == downstream && r.Operation == "list" && ctx.Err() == nil {
		next, err := a.runtimeState(ctx)
		if err != nil {
			return unavailable
		}
		_, approved, _, allowed := next.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
		if !allowed || approved != gid || !p.valid(next) {
			return denied
		}
		items, e = a.routed(ctx, s, r, g.Account, who, r.Operation, requestID, in, check)
	}
	if e == unavailable && s.Systems[r.System].Zone != a.Backend.Zone {
		return unavailable
	}
	if e != nil {
		out.Status = "FAILED"
		if e == downstream {
			a.Cache.Incr(ctx, "failures")
			a.Cache.Expire(ctx, "failures", 15*time.Second)
			if r.Operation != "list" {
				out.Status = "UNKNOWN"
				return nil
			}
		}
		return e
	}
	if failures > 0 {
		a.Cache.Del(ctx, "failures")
	}
	out.Status = "SUCCESS"
	out.Items = items
	if r.Operation != "list" {
		out.Receipt = items[0].ID
	}
	return nil
}
func (a *App) status(ctx context.Context, p Identity, id string) (Result, error) {
	var x Result
	var key, rev, gid string
	err := a.DB.QueryRow(ctx, "SELECT id,status,coalesce(receipt,0),tool,revision,grant_id FROM calls WHERE id=$1 AND instance=$2", id, p.ID).Scan(&x.ID, &x.Status, &x.Receipt, &key, &rev, &gid)
	if errors.Is(err, pgx.ErrNoRows) {
		return Result{}, denied
	}
	if err != nil {
		return Result{}, unavailable
	}
	s, err := a.runtimeState(ctx)
	if err != nil {
		return Result{}, unavailable
	}
	r, _, g, ok := s.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
	old := s.Grants[gid]
	if !ok || r.ID != rev || !p.valid(s) || old.Delegate != p.Delegate || old.Account != g.Account || !a.current(&s, r) {
		return Result{}, denied
	}
	if x.Status == "UNKNOWN" && r.Operation != "list" {
		if e := a.quota(ctx, p.ID, key); e != nil {
			return Result{}, e
		}
		who := p.ID
		if p.Delegate != "" {
			who = p.Delegate
		}
		receipt, e := a.lookupReceipt(ctx, s, r, g.Account, who, id, func(c context.Context) bool { return a.stillAllowed(c, p, r, gid, s.PolicyID) })
		if e == nil {
			x.Receipt = receipt
			x.Status = "SUCCESS"
			_, e = a.DB.Exec(ctx, `WITH changed AS(UPDATE calls SET status='SUCCESS',receipt=$1 WHERE id=$2 AND status='UNKNOWN' RETURNING id)
 INSERT INTO events(actor,action,target,detail) SELECT $3,'reconciled',id,jsonb_build_object('receiptId',$1::bigint) FROM changed`, x.Receipt, id, p.ID)
			if e != nil {
				return Result{}, unavailable
			}
		}
	}
	if r.Contract != nil {
		x.ReceiptID, x.Receipt = x.Receipt, 0
	}
	var has bool
	if a.DB.QueryRow(ctx, "SELECT result_data IS NOT NULL AND result_until>now() FROM calls WHERE id=$1", id).Scan(&has) != nil {
		return Result{}, unavailable
	}
	if has {
		x.Ref = "/v1/results/" + id
	}
	return x, nil
}
func (a *App) report(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	sql := `SELECT jsonb_build_object('success',count(*) filter(where status='SUCCESS'),'failed',count(*) filter(where status in ('FAILED','DENIED')),'unknown',count(*) filter(where status='UNKNOWN'),'running',count(*) filter(where status='RUNNING')) FROM calls`
	if a.DB.QueryRow(ctx, sql).Scan(&raw) != nil {
		return nil, unavailable
	}
	return raw, nil
}
