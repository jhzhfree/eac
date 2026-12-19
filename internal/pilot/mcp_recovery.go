package pilot

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const receiptRetries = 6

type receiptClaim struct {
	id      string
	fence   int64
	attempt int
	job     envelope
}

// Claim only uncertain writes opted in at enqueue. A crashed process leaves a
// bounded lease. No transaction or database connection is held across HTTP.
func (a *App) recoverMCP(ctx context.Context, target, actor string) (M, error) {
	if !a.available(ctx) {
		return nil, unavailable
	}
	var c receiptClaim
	var blob []byte
	err := a.DB.QueryRow(ctx, `WITH picked AS (
 SELECT id FROM calls WHERE status='UNKNOWN' AND sealed IS NOT NULL AND reviewer IS NOT NULL
 AND (receipt_lease IS NULL OR receipt_lease<=now())
 AND (($1='' AND receipt_next<=now()) OR ($1<>'' AND id=$1 AND (receipt_next IS NOT NULL OR receipt_attempts>0)))
 ORDER BY receipt_next,id FOR UPDATE SKIP LOCKED LIMIT 1)
 UPDATE calls c SET receipt_lease=now()+interval '25 seconds',receipt_attempts=receipt_attempts+1,fence=fence+1
 FROM picked WHERE c.id=picked.id RETURNING c.id,c.fence,c.receipt_attempts,c.sealed`, target).Scan(&c.id, &c.fence, &c.attempt, &blob)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, conflict
	}
	if err != nil {
		return nil, unavailable
	}
	if a.open(c.id, blob, &c.job) != nil {
		return a.finishReceipt(ctx, c, actor, receiptOutcome{}, "invalidEnvelope", false)
	}
	if target == "" && c.attempt > receiptRetries {
		return a.finishReceipt(ctx, c, actor, receiptOutcome{}, "expiredLease", false)
	}
	if a.event(ctx, actor, "mcp.receipt.claim", c.id, M{"attempt": c.attempt, "revision": c.job.Release, "fence": c.fence}) != nil {
		return nil, unavailable
	}
	s, r, ok := a.receiptAccess(ctx, c)
	if !ok {
		return a.finishReceipt(ctx, c, actor, receiptOutcome{}, "accessChanged", true)
	}
	f := a.sources[r.Source]
	check := func(ctx context.Context) bool { _, _, ok := a.receiptAccess(ctx, c); return ok }
	who := c.job.Principal.ID
	if c.job.Principal.Delegate != "" {
		who = c.job.Principal.Delegate
	}
	var out receiptOutcome
	err = a.verifySource(ctx, r)
	if err == nil {
		out, err = f.routeReceipt(ctx, s.Systems[r.System], r, who, c.id, check)
	}
	if err == denied {
		return a.finishReceipt(ctx, c, actor, receiptOutcome{}, "bindingMismatch", false)
	}
	if err != nil {
		return a.finishReceipt(ctx, c, actor, receiptOutcome{}, "queryError", true)
	}
	if !check(ctx) {
		return a.finishReceipt(ctx, c, actor, receiptOutcome{}, "accessChanged", true)
	}
	return a.finishReceipt(ctx, c, actor, out, out.Status, out.Status == "PENDING")
}

// Recovery is an internal read using the original grant, not a reuse of
// the caller's bearer token. Re-check its device, policy and deployment.
func (a *App) receiptAccess(ctx context.Context, c receiptClaim) (State, Release, bool) {
	j := c.job
	p := j.Principal
	s, err := a.state(ctx)
	if err != nil || !a.available(ctx) {
		return s, Release{}, false
	}
	r, gid, g, ok := s.permit(p.ID, j.Tool, "invoke", p.Delegate, time.Now().Unix())
	d := s.Devices[p.ID]
	if !ok || !d.ready() || s.Blocked["device/"+p.ID] || p.Stamp != digest(d) || !d.RequireProof || gid != j.Grant || g.Account != j.Account || r.ID != j.Release || s.PolicyID != j.Policy || r.MCP == nil || r.Operation != "submit" || !a.current(&s, r) {
		return s, r, false
	}
	f := a.sources[r.Source]
	if f.ReceiptTool == "" || f.Project != j.Project || f.Account != j.Account {
		return s, r, false
	}
	var live bool
	err = a.DB.QueryRow(ctx, `SELECT status='UNKNOWN' AND receipt_lease>now() AND fence=$2 AND revision=$3 AND grant_id=$4 AND instance=$5 FROM calls WHERE id=$1`, c.id, c.fence, j.Release, gid, p.ID).Scan(&live)
	return s, r, err == nil && live
}

func (a *App) finishReceipt(ctx context.Context, c receiptClaim, actor string, out receiptOutcome, reason string, retry bool) (M, error) {
	status := "UNKNOWN"
	if out.valid() && out.Status != "PENDING" {
		status = out.Status
	}
	retry = retry && c.attempt < receiptRetries && status == "UNKNOWN"
	delay := 5 << min(5, max(0, c.attempt-1))
	detail := M{"status": status, "reason": reason, "attempt": c.attempt, "retry": retry, "receiptId": out.Receipt, "fence": c.fence}
	tag, err := a.DB.Exec(ctx, `WITH changed AS(
 UPDATE calls SET status=$3,receipt=NULLIF($4::bigint,0),receipt_lease=NULL,
 receipt_next=CASE WHEN $5 THEN now()+make_interval(secs=>$6) END
 WHERE id=$1 AND fence=$2 AND status='UNKNOWN' AND receipt_lease>now() RETURNING id)
 INSERT INTO events(actor,action,target,detail) SELECT $7,'mcp.receipt.result',id,$8::jsonb FROM changed`,
		c.id, c.fence, status, out.Receipt, retry, delay, actor, detail)
	if err != nil {
		return nil, unavailable
	}
	if tag.RowsAffected() != 1 {
		return nil, conflict
	}
	return M{"status": status, "receipt": out.Receipt, "retry": retry}, nil
}
