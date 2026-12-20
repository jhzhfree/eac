package pilot

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

func (a *App) auditPage(r *http.Request, u Actor) (json.RawMessage, error) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit == 0 {
		limit = 200
	}
	if page < 0 || page > 10000 || limit < 1 || limit > 500 {
		return nil, invalid
	}
	var times [2]*time.Time
	for i, k := range []string{"from", "until"} {
		if v := q.Get(k); v != "" {
			t, e := time.Parse(time.RFC3339, v)
			if e != nil {
				return nil, invalid
			}
			times[i] = &t
		}
	}
	var raw json.RawMessage
	e := a.DB.QueryRow(r.Context(), `SELECT coalesce(jsonb_agg(t ORDER BY t.seq DESC),'[]') FROM (
 SELECT seq,at,actor,action,target,detail FROM events
 WHERE ($1='' OR actor=$1) AND ($2='' OR target=$2 OR detail->>'key'=$2)
 AND ($3='' OR detail->>'status'=$3 OR action=$3)
 AND ($4='' OR target=$4 OR detail->>'traceId'=$4)
 AND ($5::timestamptz IS NULL OR at>=$5) AND ($6::timestamptz IS NULL OR at<$6)
 ORDER BY seq DESC LIMIT $7 OFFSET $8)t`, q.Get("actor"), q.Get("resource"), q.Get("status"), q.Get("trace"), times[0], times[1], limit, limit*page).Scan(&raw)
	if e != nil {
		return nil, unavailable
	}
	if q.Get("export") == "1" && a.event(r.Context(), u.ID, "export", "events", M{"filterHash": digest(q), "page": page, "limit": limit}) != nil {
		return nil, unavailable
	}
	return raw, nil
}
func (a *App) alerts(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	e := a.DB.QueryRow(ctx, `SELECT jsonb_build_object(
  'receiptAnomalies',(SELECT count(*) FROM eac_delivery WHERE receipt_state IN ('mismatch','unavailable','held') OR receipt_due<now()-interval '1 minute'),
 'deliveryFailed',(SELECT count(*) FROM eac_delivery WHERE sent IS NULL AND attempts>=6 AND due<now()),
 'deliveryDelayed',(SELECT count(*) FROM eac_delivery WHERE sent IS NULL AND due<now()-interval '1 minute'),
 'leaseStale',(SELECT count(*) FROM eac_lease_health WHERE checked<now()-interval '60 seconds'),
 'leaseFailures',(SELECT count(*) FROM eac_lease_health WHERE failures>=3),
 'leaseOverdue',(SELECT count(*) FROM eac_lease WHERE due<now()-interval '30 seconds'),
 'leaseRetries',(SELECT count(*) FROM eac_lease WHERE attempts>=3),
 'unknown',(SELECT count(*) FROM calls WHERE status='UNKNOWN'),
 'backlog',(SELECT count(*) FROM calls WHERE status IN ('QUEUED','LEASED') AND started<now()-interval '30 seconds'),
 'pending',(SELECT count(*) FROM calls WHERE status='PENDING_APPROVAL'),
 'identityOutages',(SELECT count(*) FROM events WHERE at>now()-interval '5 minutes' AND action='identity.unavailable'),
 'identityFailures',(SELECT count(*) FROM events WHERE at>now()-interval '5 minutes' AND detail->>'reason'='INVALID_CREDENTIAL'),
 'revocationDelay',(SELECT count(*) FROM eac_connection WHERE status='REVOCATION_PENDING' AND changed<now()-interval '5 seconds'),
 'auditDelay',(SELECT count(*) FROM calls c WHERE c.started>now()-interval '1 day' AND c.started<now()-interval '30 seconds' AND NOT EXISTS(SELECT 1 FROM events e WHERE e.target=c.id)),
 'connectorFailures',(SELECT count(*) FROM calls WHERE started>now()-interval '5 minutes' AND status IN ('UNKNOWN','FAILED'))
 )`).Scan(&raw)
	return raw, e
}

// Reconciliation can confirm a receipt, never trigger another write.
func (a *App) reconcile(ctx context.Context, u Actor, c decision) (M, error) {
	if u.Role != "operator" || len(c.Reason) < 1 || len(c.Reason) > 160 {
		return nil, denied
	}
	var gid, rev, key, id string
	var blob []byte
	if a.DB.QueryRow(ctx, "SELECT grant_id,revision,tool,instance,sealed FROM calls WHERE id=$1 AND status='UNKNOWN' AND digest=$2", c.ID, c.Digest).Scan(&gid, &rev, &key, &id, &blob) != nil {
		return nil, conflict
	}
	s, e := a.state(ctx)
	if e != nil {
		return nil, unavailable
	}
	g := s.Grants[gid]
	r, grantID, current, ok := s.permit(id, key, "invoke", g.Delegate, time.Now().Unix())
	if !ok || r.ID != rev || r.Operation == "list" || !a.current(&s, r) || current.Account != g.Account || a.scope(u) != "" && a.scope(u) != r.System {
		return nil, denied
	}
	d := s.Devices[id]
	p := Identity{ID: id, Delegate: g.Delegate}
	var job envelope
	employeeApproval := d.employeeApproval()
	workloadActive := func(ctx context.Context, p Identity, d Device, r Release) bool {
		return p.Stamp == digest(d) && a.octopOAActive(ctx, p, d) == nil && a.qwenPawActive(ctx, p, d, r) == nil
	}
	if employeeApproval {
		if grantID != gid || !isEmployeeApproval(r) || a.open(c.ID, blob, &job) != nil ||
			job.Principal.ID != id || job.Project != a.project(s, r, g.Account) || !workloadActive(ctx, job.Principal, d, r) {
			return nil, denied
		}
		p = job.Principal
	}
	if a.event(ctx, u.ID, "reconcile", c.ID, M{"reason": c.Reason, "account": g.Account}) != nil {
		return nil, unavailable
	}
	if r.MCP != nil {
		if a.sources[r.Source].ReceiptTool == "" {
			return M{"status": "UNKNOWN"}, nil
		}
		return a.recoverMCP(ctx, c.ID, u.ID)
	}
	receipt, e := a.lookupReceipt(ctx, s, r, g.Account, p.subject(d), c.ID, job.Arguments, func(ctx context.Context) bool {
		next, err := a.state(ctx)
		if err != nil {
			return false
		}
		rr, approved, gg, yes := next.permit(id, key, "invoke", g.Delegate, time.Now().Unix())
		if !yes || rr.ID != r.ID || gg.Account != g.Account || !a.current(&next, rr) {
			return false
		}
		return !employeeApproval || approved == gid && job.Project == a.project(next, rr, gg.Account) && workloadActive(ctx, p, next.Devices[id], rr)
	})
	state := receiptResolution(d, r, e)
	if state == "" {
		return M{"status": "UNKNOWN"}, nil
	}
	updated, e := a.recordReconciliation(ctx, c.ID, u.ID, state, receipt)
	if e != nil || !updated {
		return nil, conflict
	}
	return M{"status": state, "receipt": receipt}, nil
}

func receiptResolution(d Device, r Release, err error) string {
	switch {
	case err == nil:
		return "SUCCESS"
	case err == oaReceiptNotApplied && d.QwenPawEmployeeID != "" && isOAProcessing(r):
		return "RECONCILED_NOT_APPLIED"
	default:
		return ""
	}
}

func (a *App) recordReconciliation(ctx context.Context, id, actor, state string, receipt int64) (bool, error) {
	tag, err := a.DB.Exec(ctx, `WITH changed AS (
 UPDATE calls SET status=$1,receipt=$2 WHERE id=$3 AND status='UNKNOWN' RETURNING id
 ) INSERT INTO events(actor,action,target,detail)
 SELECT $4,'reconciled',id,jsonb_build_object('receiptId',$2::bigint,'status',$1::text) FROM changed`, state, receipt, id, actor)
	return tag.RowsAffected() == 1, err
}
