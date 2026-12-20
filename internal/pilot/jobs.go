package pilot

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jhzhfree/eac/internal/iam"
	"time"
)

// StandardSchema adds job state to the existing single-enterprise ledger.
const StandardSchema = brokerSchema + leaseSchema + `CREATE TABLE IF NOT EXISTS eac_notice(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),created timestamptz NOT NULL DEFAULT clock_timestamp(),
 system text NOT NULL,kind text NOT NULL,tool text NOT NULL,previous text NOT NULL,revision text NOT NULL,
 risk text NOT NULL,audience jsonb NOT NULL);
 CREATE INDEX IF NOT EXISTS eac_notice_latest ON eac_notice(created DESC);
 CREATE TABLE IF NOT EXISTS eac_notice_read(notice uuid REFERENCES eac_notice(id),reader text NOT NULL,
 acknowledged timestamptz NOT NULL DEFAULT clock_timestamp(),PRIMARY KEY(notice,reader));` + deliverySchema + `
 CREATE TABLE IF NOT EXISTS eac_rotation(
 account text PRIMARY KEY, owner uuid NOT NULL, until_at timestamptz NOT NULL);
 ALTER TABLE control ADD COLUMN IF NOT EXISTS generation uuid NOT NULL DEFAULT gen_random_uuid();
 CREATE OR REPLACE FUNCTION eac_control_changed() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN NEW.generation:=gen_random_uuid(); RETURN NEW; END $$;
 CREATE OR REPLACE TRIGGER eac_generation BEFORE UPDATE ON control FOR EACH ROW EXECUTE FUNCTION eac_control_changed();
 ALTER TABLE calls
 ADD COLUMN IF NOT EXISTS receipt_next timestamptz,
 ADD COLUMN IF NOT EXISTS receipt_lease timestamptz,
 ADD COLUMN IF NOT EXISTS receipt_attempts integer NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS oa_reconciliation_requested_at timestamptz,
 ADD COLUMN IF NOT EXISTS sealed bytea,
 ADD COLUMN IF NOT EXISTS expires timestamptz,
 ADD COLUMN IF NOT EXISTS due timestamptz,
 ADD COLUMN IF NOT EXISTS fence bigint NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS reviewer text,
 ADD COLUMN IF NOT EXISTS result_data bytea,
 ADD COLUMN IF NOT EXISTS result_until timestamptz;
 CREATE INDEX IF NOT EXISTS eac_mcp_receipt_due ON calls(receipt_next) WHERE status='UNKNOWN' AND receipt_next IS NOT NULL;
 CREATE INDEX IF NOT EXISTS eac_open_revision ON calls(revision) WHERE status IN ('PENDING_APPROVAL','LEASED','QUEUED','DISPATCHING','UNKNOWN','RUNNING');
 CREATE INDEX IF NOT EXISTS eac_pending ON calls(status,due) WHERE status IN ('QUEUED','LEASED','PENDING_APPROVAL','DISPATCHING');
 CREATE INDEX IF NOT EXISTS eac_events_at ON events(at);`

type envelope struct {
	Arguments                                                                M `json:"arguments"`
	Principal                                                                Identity
	Input                                                                    Input
	Release, Grant, Policy, Account, Project, Tool, Owner, Applicant, System string
}

func box(secret string) (cipher.AEAD, error) {
	if len(secret) < 32 {
		return nil, unavailable
	}
	key := sha256.Sum256([]byte(secret))
	b, e := aes.NewCipher(key[:])
	if e != nil {
		return nil, e
	}
	return cipher.NewGCMWithRandomNonce(b)
}
func (a *App) seal(id string, v any) ([]byte, error) {
	b, e := box(a.StorageKey)
	if e != nil {
		return nil, e
	}
	raw, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	return b.Seal(nil, nil, raw, []byte(id)), nil
}
func (a *App) open(id string, blob []byte, v any) error {
	b, e := box(a.StorageKey)
	if e != nil {
		return unavailable
	}
	raw, e := b.Open(nil, nil, blob, []byte(id))
	if e != nil && a.PreviousKey != "" {
		if old, err := box(a.PreviousKey); err == nil {
			raw, e = old.Open(nil, nil, blob, []byte(id))
		}
	}
	if e != nil || json.Unmarshal(raw, v) != nil {
		return unavailable
	}
	return nil
}
func (a *App) enqueue(ctx context.Context, p Identity, s State, r Release, gid string, in Input, hash string) (Result, error) {
	var out Result
	d := s.Devices[p.ID]
	if r.Operation == "submit" && (!d.RequireProof || d.QwenPawEmployeeID != "" && !p.QwenPawProof) {
		return out, denied
	}
	if r.Operation == "submit" && gitLabDeliverySystem(r.System) &&
		(p.QwenPawDeliveryRun == "" || in.Key != p.QwenPawDeliveryRun) {
		return out, denied
	}
	sub := s.Grants[gid]
	id := iam.ID()
	j := envelope{Arguments: in.args, Principal: p, Input: in, Release: r.ID, Grant: gid, Policy: s.PolicyID, Account: sub.Account, Project: a.project(s, r, sub.Account), Tool: r.key(), Owner: s.Devices[p.ID].Owner, Applicant: sub.Author, System: r.System}
	if r.Contract != nil && (j.Project == "" || !a.member(s, r.System, sub.Account).writes()) {
		return out, denied
	}
	blob, e := a.seal(id, j)
	if e != nil {
		return out, unavailable
	}
	status := "QUEUED"
	if r.Operation == "submit" {
		status = "PENDING_APPROVAL"
	}
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return out, unavailable
	}
	defer tx.Rollback(ctx)
	var saved, savedGrant string
	auto := r.MCP != nil && r.Operation == "submit" && a.sources[r.Source] != nil && a.sources[r.Source].ReceiptTool != ""
	e = tx.QueryRow(ctx, `INSERT INTO calls(id,instance,tool,revision,grant_id,request_key,digest,status,sealed,expires,due,receipt_next)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,least(now()+interval '10 minutes',to_timestamp($10)),now(),case when $11 then now() end)
 ON CONFLICT(instance,tool,request_key) DO UPDATE SET digest=calls.digest RETURNING id,status,digest,grant_id,coalesce(receipt,0),expires`, id, p.ID, r.key(), r.ID, gid, emptyRandom(in.Key), hash, status, blob, min(sub.Expires, p.Until), auto).Scan(&out.ID, &out.Status, &saved, &savedGrant, &out.Receipt, &out.ExpiresAt)
	if e != nil {
		return Result{}, unavailable
	}
	if r.Contract != nil || r.MCP != nil {
		out.ReceiptID, out.Receipt = out.Receipt, 0
	}
	if d.employeeApproval() && gid != savedGrant {
		return Result{}, denied
	}
	if saved != hash {
		return Result{}, mismatch
	}
	if out.ID == id {
		info := M{"revision": r.ID, "key": r.key(), "digest": hash, "delegate": p.Delegate, "account": sub.Account, "policy": s.PolicyID, "platform": d.Platform, "app": d.App}
		if d.OctopEmployeeID > 0 {
			info["employeeId"], info["agentId"] = d.OctopEmployeeID, d.Agent
		} else if d.QwenPawEmployeeID != "" {
			info["employeeId"], info["hubInstance"] = d.QwenPawEmployeeID, d.Agent
		}
		_, e = tx.Exec(ctx, "INSERT INTO events(actor,action,target,detail) VALUES($1,$2,$3,$4)", p.ID, status, id, info)
	}
	if e != nil || tx.Commit(ctx) != nil {
		return Result{}, unavailable
	}
	return out, nil
}

var approvalMissing = errors.New("APPROVAL_NOT_FOUND")

// Match the original payload and grant before reading or reconciling a request.
func (a *App) workloadApprovalStatus(ctx context.Context, s State, p Identity, r Release, in Input) (Result, error) {
	id, err := a.workloadApprovalID(ctx, s, p, r, in)
	if err != nil {
		return Result{}, err
	}
	return a.status(ctx, p, id)
}

func (a *App) workloadApprovalID(ctx context.Context, s State, p Identity, r Release, in Input) (string, error) {
	_, grant, g, ok := s.permit(p.ID, r.key(), "invoke", "", time.Now().Unix())
	if !ok {
		return "", denied
	}
	if !r.accepts(in) {
		return "", invalid
	}
	if err := a.quota(ctx, p.ID, r.key()); err != nil {
		return "", err
	}
	var id, hash, savedGrant string
	err := a.DB.QueryRow(ctx, "SELECT id,digest,grant_id FROM calls WHERE instance=$1 AND tool=$2 AND request_key=$3", p.ID, r.key(), in.Key).Scan(&id, &hash, &savedGrant)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", approvalMissing
	}
	if err != nil {
		return "", unavailable
	}
	if savedGrant != grant {
		return "", denied
	}
	if hash != callDigest(p, g, r, in) {
		return "", mismatch
	}
	return id, nil
}

type decision struct{ ID, Digest, Action, Reason string }

func (a *App) decide(ctx context.Context, u Actor, c decision) error {
	if len(c.Reason) == 0 || len(c.Reason) > 160 {
		return invalid
	}
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return unavailable
	}
	defer tx.Rollback(ctx)
	var blob []byte
	var state, hash, reviewer string
	var live bool
	e = tx.QueryRow(ctx, "SELECT sealed,status,digest,coalesce(reviewer,''),coalesce(expires>now(),false) FROM calls WHERE id=$1 FOR UPDATE", c.ID).Scan(&blob, &state, &hash, &reviewer, &live)
	if e != nil || hash != c.Digest {
		return denied
	}
	var j envelope
	if a.open(c.ID, blob, &j) != nil || a.scope(u) != "" && a.scope(u) != j.System {
		return denied
	}
	next := ""
	switch c.Action {
	case "approve", "reject":
		if u.Role != "reviewer" || u.ID == j.Applicant || u.ID == j.Principal.ID || u.ID == j.Principal.Delegate || u.ID == j.Owner {
			return denied
		}
		next = "REJECTED"
		if c.Action == "approve" {
			next = "QUEUED"
		}
		if reviewer == u.ID && state == next {
			return nil
		}
		if state != "PENDING_APPROVAL" || !live {
			return conflict
		}
	case "cancel":
		if u.Role != "operator" && u.ID != j.Applicant {
			return denied
		}
		if state != "QUEUED" && state != "LEASED" && state != "PENDING_APPROVAL" {
			return conflict
		}
		next = "CANCELLED"
	default:
		return invalid
	}
	_, e = tx.Exec(ctx, "UPDATE calls SET status=$2,reviewer=$3,due=now()+interval '2 seconds',fence=fence+1 WHERE id=$1", c.ID, next, u.ID)
	if e != nil {
		return unavailable
	}
	_, e = tx.Exec(ctx, "INSERT INTO events(actor,action,target,detail) VALUES($1,$2,$3,$4)", u.ID, c.Action, c.ID, M{"digest": hash, "reason": c.Reason, "status": next})
	if e != nil || tx.Commit(ctx) != nil {
		return unavailable
	}
	return nil
}
func (a *App) jobs(ctx context.Context, u Actor, reconciliationRequested bool) ([]M, error) {
	rows, e := a.DB.Query(ctx, `SELECT id,status,digest,sealed,expires,coalesce(receipt,0),started,receipt_attempts,receipt_next,receipt_lease,oa_reconciliation_requested_at
 FROM calls WHERE sealed IS NOT NULL AND (NOT $1 OR (status='UNKNOWN' AND oa_reconciliation_requested_at IS NOT NULL))
 ORDER BY (status='PENDING_APPROVAL') DESC, started DESC LIMIT 200`, reconciliationRequested)
	if e != nil {
		return nil, unavailable
	}
	defer rows.Close()
	out := []M{}
	for rows.Next() {
		var id, status, hash string
		var blob []byte
		var expiry, started time.Time
		var receipt int64
		var attempts int
		var next, lease, requested *time.Time
		var j envelope
		if rows.Scan(&id, &status, &hash, &blob, &expiry, &receipt, &started, &attempts, &next, &lease, &requested) != nil || a.open(id, blob, &j) != nil {
			return nil, unavailable
		}
		if a.scope(u) != "" && a.scope(u) != j.System || u.Role == "user" && j.Principal.Delegate != u.ID {
			continue
		}
		m := M{"id": id, "status": status, "digest": hash, "expires": expiry, "started": started, "instance": j.Principal.ID, "delegate": j.Principal.Delegate, "owner": j.Owner, "applicant": j.Applicant, "tool": j.Tool, "revision": j.Release, "account": j.Account, "project": j.Project, "receipt": receipt, "risk": "R2"}
		if requested != nil {
			m["reconciliationRequestedAt"] = requested
		}
		if status == "UNKNOWN" && (next != nil || attempts > 0) {
			m["receiptAttempts"] = attempts
			m["receiptNext"] = next
			m["receiptLease"] = lease
		}
		if j.Input.Key == "" {
			m["risk"] = "R0"
		}
		if u.Role == "reviewer" || u.ID == j.Applicant {
			if j.Arguments != nil {
				m["arguments"] = j.Arguments
			} else {
				m["title"] = j.Input.Title
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RunJobs uses bounded contexts and never re-sends a write after the dispatch boundary.
func (a *App) RunJobs(ctx context.Context) {
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			work, cancel := context.WithTimeout(ctx, 12*time.Second)
			a.work(work)
			cancel()
		}
	}
}
func (a *App) work(ctx context.Context) {
	if !a.available(ctx) {
		return
	}
	if _, e := a.DB.Exec(ctx, `WITH lost AS (
 UPDATE calls SET status='UNKNOWN' WHERE status='RUNNING' AND started<now()-interval '45 seconds' RETURNING id,instance,tool,revision
 ) INSERT INTO events(actor,action,target,detail) SELECT instance,'dispatch.expired',id,jsonb_build_object('key',tool,'revision',revision,'status','UNKNOWN') FROM lost`); e != nil {
		return
	}
	if _, e := a.DB.Exec(ctx, `UPDATE calls SET status=case when status='DISPATCHING' then 'UNKNOWN' else 'EXPIRED' end
 WHERE (status='DISPATCHING' AND due<now()) OR (status IN ('PENDING_APPROVAL','QUEUED','LEASED') AND expires<=now());
 UPDATE calls SET result_data=NULL WHERE result_data IS NOT NULL AND result_until<now();
 UPDATE calls SET sealed=NULL WHERE sealed IS NOT NULL AND expires<now()-interval '24 hours' AND status NOT IN ('UNKNOWN','DISPATCHING')`); e != nil {
		return
	}
	var id, reviewer string
	var blob []byte
	var fence int64
	err := a.DB.QueryRow(ctx, `WITH picked AS (SELECT id FROM calls WHERE status IN ('QUEUED','LEASED') AND due<=now() AND expires>now() ORDER BY due FOR UPDATE SKIP LOCKED LIMIT 1)
 UPDATE calls c SET status='LEASED',due=now()+interval '20 seconds',fence=fence+1 FROM picked WHERE picked.id=c.id RETURNING c.id,c.sealed,c.fence,coalesce(c.reviewer,'')`).Scan(&id, &blob, &fence, &reviewer)
	if errors.Is(err, pgx.ErrNoRows) || err != nil {
		return
	}
	var j envelope
	if a.open(id, blob, &j) != nil {
		return
	}
	s, e := a.state(ctx)
	if e != nil {
		return
	}
	p := j.Principal
	r, gid, g, ok := s.permit(p.ID, j.Tool, "invoke", p.Delegate, time.Now().Unix())
	j.Input.args = j.Arguments
	valid := ok && r.accepts(j.Input) && gid == j.Grant && r.ID == j.Release && a.current(&s, r) && p.valid(s) && s.PolicyID == j.Policy && a.project(s, r, g.Account) == j.Project && g.Account == j.Account && (r.Operation == "list" || reviewer != "" && s.Devices[p.ID].RequireProof)
	result := Result{ID: id, Status: "DENIED"}
	if valid {
		const dispatch = `UPDATE calls SET status='DISPATCHING',due=now()+interval '30 seconds'
 WHERE id=$1 AND status='LEASED' AND fence=$2 AND expires>now() AND due>now()`
		tag, e := a.DB.Exec(ctx, `WITH started AS (`+dispatch+` RETURNING id,instance)
 INSERT INTO events(actor,action,target,detail) SELECT instance,'dispatch.started',id,'{}'::jsonb FROM started`, id, fence)
		if e != nil || tag.RowsAffected() != 1 {
			return
		}
		e = a.dispatch(ctx, p, j.Tool, gid, g, r, p.subject(s.Devices[p.ID]), j.Input, &result, fence, j.Policy)
		if e != nil && result.Status == "DENIED" && (e == limited || e == unavailable) && fence < 5 {
			// Only retry known pre-dispatch failures.
			a.DB.Exec(ctx, "UPDATE calls SET status='QUEUED',due=now()+interval '2 seconds' WHERE id=$1 AND fence=$2 AND status='DISPATCHING'", id, fence)
			return
		}
	}
	var data []byte
	if result.Status == "SUCCESS" {
		var payload any = result.Items
		if r.Contract != nil || r.MCP != nil {
			payload = result.Records
		}
		data, e = a.seal("result/"+id, payload)
		if e != nil {
			return
		}
	}
	_, _ = a.DB.Exec(ctx, `WITH finished AS (UPDATE calls SET status=$3,receipt=$4,result_data=$5,result_until=now()+interval '10 minutes' WHERE id=$1 AND fence=$2 AND status IN ('LEASED','DISPATCHING') RETURNING id)
 INSERT INTO events(actor,action,target,detail) SELECT $6,'result',id,$7::jsonb FROM finished`, id, fence, result.Status, result.Receipt+result.ReceiptID, data, p.ID, M{"status": result.Status, "receiptId": result.Receipt + result.ReceiptID, "account": j.Account, "delegate": p.Delegate, "revision": j.Release, "key": j.Tool, "reviewer": reviewer, "fence": fence})
}

type asyncKey struct{}
