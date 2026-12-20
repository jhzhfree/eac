package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
)

type Identity struct {
	ID, Delegate, Stamp   string
	Until                 int64
	OctopGeneration       string `json:",omitempty"`
	QwenPawGeneration     string `json:",omitempty"`
	QwenPawProof          bool   `json:",omitempty"`
	QwenPawDeliveryRun    string `json:",omitempty"`
	QwenPawProject        string `json:",omitempty"`
	QwenPawSource         bool   `json:",omitempty"`
	QwenPawObserve        bool   `json:",omitempty"`
	QwenPawLegacyPipeline string `json:",omitempty"`
}

func (p Identity) valid(s State) bool {
	d := s.Devices[p.ID]
	return p.Until > time.Now().Unix() && d.ready() && !s.Blocked["device/"+p.ID] && p.Stamp == digest(d)
}

func (p Identity) subject(d Device) string {
	if d.OctopEmployeeID > 0 {
		return "octop-employee-" + strconv.FormatInt(d.OctopEmployeeID, 10)
	}
	if d.QwenPawEmployeeID != "" {
		return "qwenpaw-employee-" + d.QwenPawEmployeeID
	}
	if p.Delegate != "" {
		return p.Delegate
	}
	return p.ID
}

type Result struct {
	Records   *[]M       `json:"records,omitempty"`
	ReceiptID int64      `json:"receiptId,omitempty"`
	Ref       string     `json:"resultRef,omitempty"`
	ID        string     `json:"invocationId"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"-"`
	ticketResult
}

var mismatch = errors.New("IDEMPOTENCY_CONFLICT")
var staleSource = errors.New("GITLAB_SOURCE_CHANGED")

func callDigest(p Identity, g Grant, r Release, in Input) string {
	hash := digest([]any{in, p.Delegate, g.Account, r.ID})
	if r.Contract != nil || r.MCP != nil {
		return digest([]any{hash, in.args})
	}
	return hash
}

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
	if p.QwenPawObserve && r.Operation != "list" {
		return out, denied
	}
	if !r.accepts(in) || (r.Contract != nil || r.MCP != nil) && r.Operation != "submit" && ctx.Value(asyncKey{}) == true {
		return out, invalid
	}
	if e = a.admit(ctx, p.ID, key, r.Operation == "list" && ctx.Value(asyncKey{}) != true); e != nil {
		return out, e
	}
	d := s.Devices[p.ID]
	hash := callDigest(p, g, r, in)
	if r.Operation == "submit" || r.Operation == "list" && ctx.Value(asyncKey{}) == true {
		return a.enqueue(ctx, p, s, r, gid, in, hash)
	}
	id := iam.ID()
	var stored string
	// An accepted call survives disconnects. On duplicate only return the original receipt.
	info := M{"platform": d.Platform, "app": d.App, "policy": s.PolicyID, "key": key, "revision": r.ID, "grant": gid, "delegate": p.Delegate, "account": g.Account, "traceId": id}
	if d.OctopEmployeeID > 0 {
		info["employeeId"], info["agentId"] = d.OctopEmployeeID, d.Agent
	} else if d.QwenPawEmployeeID != "" {
		info["employeeId"], info["hubInstance"] = d.QwenPawEmployeeID, d.Agent
	}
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
		if r.Contract != nil || r.MCP != nil {
			out.ReceiptID, out.Receipt = out.Receipt, 0
		}
		return out, nil
	}
	out.Status = "DENIED"
	e = a.dispatch(ctx, p, key, gid, g, r, p.subject(d), in, &out, 0, s.PolicyID)
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	info["status"] = out.Status
	if r.Contract != nil || r.MCP != nil {
		info["receiptId"] = out.ReceiptID
	} else {
		out.recordTicket(info)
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
	} else if r.MCP != nil {
		circuit += ":mcp:" + r.Source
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
	d := s.Devices[p.ID]
	if d.externalWorkload() && in.args["asset_id"] != a.project(s, r, g.Account) {
		return denied
	}
	if p.QwenPawDeliveryRun != "" && (in.args["asset_id"] != p.QwenPawProject ||
		r.Operation == "submit" && in.Key != p.QwenPawDeliveryRun) {
		return denied
	}
	if err := a.qwenPawActive(ctx, p, d, r); err != nil {
		return err
	}
	check := func(c context.Context) bool {
		if fence != 0 {
			var live bool
			if a.DB.QueryRow(c, "SELECT status='DISPATCHING' AND fence=$2 AND expires>now() AND due>now() FROM calls WHERE id=$1", out.ID, fence).Scan(&live) != nil || !live {
				return false
			}
		}
		return a.stillAllowed(c, p, r, gid, policy) && a.qwenPawOAWriteActive(c, p, d, r) == nil
	}
	if r.Contract != nil {
		if r.Operation == "submit" && (fence == 0 || r.System != "oa" && !gitLabDeliverySystem(r.System) && !check(ctx)) {
			return denied
		}
		rows, receipt, e := a.routeREST(ctx, s, r, g.Account, who, out.ID, in.args, "invoke", check)
		if e != nil {
			if e == unavailable || e == denied {
				return e
			}
			if e == staleSource {
				out.Status = "STALE"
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
		track := func(err error) {
			if r.MCP == nil {
				return
			}
			if err == downstream || err == unavailable {
				pipe := a.Cache.TxPipeline()
				pipe.Incr(ctx, circuit)
				pipe.Expire(ctx, circuit, 15*time.Second)
				_, _ = pipe.Exec(ctx)
			} else if err == nil && failures > 0 {
				a.Cache.Del(ctx, circuit)
			}
		}
		if e := a.verifySource(ctx, r); e != nil {
			track(e)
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
			if f.Approval && (fence == 0 || r.Operation != "submit" || !a.Backend.Writes) {
				return denied
			}
			rows, receipt, err := f.routeRecords(ctx, s.Systems[r.System], r, who, out.ID, in.args, fence, check)
			track(err)
			// Never requeue a write once the upstream may have accepted the request.
			if err != nil && f.Approval {
				out.Status = "UNKNOWN"
				if err == denied {
					return a.quarantine(ctx, r)
				}
				return nil
			}
			out.ReceiptID = receipt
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
		return a.dispatchTicketSource(ctx, f, g, who, in, out, r)
	}
	return a.dispatchTickets(ctx, s, p, key, gid, g, r, who, in, out, check, failures)
}
func (a *App) status(ctx context.Context, p Identity, id string) (Result, error) {
	var x Result
	var key, rev, gid string
	err := a.DB.QueryRow(ctx, "SELECT id,status,coalesce(receipt,0),tool,revision,grant_id,expires FROM calls WHERE id=$1 AND instance=$2", id, p.ID).Scan(&x.ID, &x.Status, &x.Receipt, &key, &rev, &gid, &x.ExpiresAt)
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
	r, current, g, ok := s.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
	old := s.Grants[gid]
	d := s.Devices[p.ID]
	if !ok || r.ID != rev || !p.valid(s) || old.Delegate != p.Delegate || old.Account != g.Account || !a.current(&s, r) {
		return Result{}, denied
	}
	if d.employeeApproval() && (gid != current || !isEmployeeApproval(r)) {
		return Result{}, denied
	}
	if x.Status == "UNKNOWN" && r.MCP == nil && r.Operation != "list" {
		if e := a.quota(ctx, p.ID, key); e != nil {
			return Result{}, e
		}
		var args M
		if gitLabDeliverySystem(r.System) || isOAProcessing(r) {
			var sealed []byte
			var job envelope
			if a.DB.QueryRow(ctx, "SELECT sealed FROM calls WHERE id=$1 AND instance=$2", id, p.ID).Scan(&sealed) != nil ||
				a.open(id, sealed, &job) != nil {
				return Result{}, unavailable
			}
			args = job.Arguments
		}
		receipt, e := a.lookupReceipt(ctx, s, r, g.Account, p.subject(d), id, args, func(c context.Context) bool { return a.stillAllowed(c, p, r, gid, s.PolicyID) })
		if state := receiptResolution(d, r, e); state != "" {
			if _, e = a.recordReconciliation(ctx, id, p.ID, state, receipt); e != nil {
				return Result{}, unavailable
			}
			if a.DB.QueryRow(ctx, "SELECT status,coalesce(receipt,0) FROM calls WHERE id=$1", id).Scan(&x.Status, &x.Receipt) != nil {
				return Result{}, unavailable
			}
		}
	}
	if r.Contract != nil || r.MCP != nil {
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
	sql := `SELECT jsonb_build_object('success',count(*) filter(where status='SUCCESS'),'failed',count(*) filter(where status in ('FAILED','DENIED','STALE')),'unknown',count(*) filter(where status='UNKNOWN'),'running',count(*) filter(where status='RUNNING')) FROM calls`
	if a.DB.QueryRow(ctx, sql).Scan(&raw) != nil {
		return nil, unavailable
	}
	return raw, nil
}
