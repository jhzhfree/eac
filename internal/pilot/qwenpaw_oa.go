package pilot

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	oaWithdrawTool  = "withdraw_oa_processing"
	oaTimelineTool  = "get_oa_processing_timeline"
	oaReconcileTool = "request_oa_processing_reconciliation"
)

var (
	oaApprovalConflict  = errors.New("OA_APPROVAL_STATE_CONFLICT")
	oaReceiptNotApplied = errors.New("OA_RECEIPT_NOT_APPLIED")
)

type oaPriorApplication struct {
	Version  int64  `json:"expected_version"`
	Comment  string `json:"comment"`
	Previous string `json:"previous_invocation_id"`
}

type oaEmployeeArguments struct {
	Project  string              `json:"asset_id"`
	Order    string              `json:"work_order_id"`
	Version  int64               `json:"expected_version"`
	Action   string              `json:"action"`
	Comment  string              `json:"comment"`
	Previous string              `json:"previous_invocation_id"`
	Prior    *oaPriorApplication `json:"previous_application"`
}

func oaApprovalTool(name string) bool {
	switch name {
	case oaStatusTool, oaTimelineTool, oaWithdrawTool, oaReconcileTool:
		return true
	default:
		return false
	}
}

func oaApplicationSchema(r Release, submit bool) M {
	schema := r.Contract.InputSchema()
	fields := schema["properties"].(map[string]any)
	delete(fields, "key")
	schema["required"] = slices.DeleteFunc(schema["required"].([]string), func(key string) bool { return key == "key" })
	id := M{"type": "string", "pattern": oaID.String()}
	fields["previous_invocation_id"] = id
	if submit {
		fields["previous_application"] = M{
			"type": "object", "additionalProperties": false,
			"required": []string{"expected_version", "comment"},
			"properties": M{
				"expected_version":       M{"type": "integer", "minimum": 1, "maximum": oaMaxVersion},
				"comment":                M{"type": "string", "minLength": 1, "maxLength": oaCommentMax},
				"previous_invocation_id": id,
			},
		}
	}
	return schema
}

func oaApplicationKey(project, order string, version int64, previous string) string {
	if previous != "" {
		return digest([]any{"oa-reapplication", previous})
	}
	return digest([]any{project, order, version})
}

func (a *App) verifyOAReapplication(ctx context.Context, s State, p Identity, r Release, args oaEmployeeArguments) error {
	prior := args.Prior
	if prior == nil || prior.Previous != "" && !oaID.MatchString(prior.Previous) {
		return invalid
	}
	in := Input{
		Key: oaApplicationKey(args.Project, args.Order, prior.Version, prior.Previous),
		args: M{
			"asset_id": args.Project, "work_order_id": args.Order,
			"expected_version": float64(prior.Version), "action": args.Action, "comment": prior.Comment,
		},
	}
	if !oaInput(in, true, prior.Version, args.Action, prior.Comment) {
		return invalid
	}
	id, e := a.workloadApprovalID(ctx, s, p, r, in)
	if e != nil {
		return e
	}
	if id != args.Previous {
		return denied
	}
	state, e := a.oaApprovalSnapshot(ctx, id, p.ID)
	if e != nil {
		return e
	}
	switch state["status"] {
	case "EXPIRED", "WITHDRAWN", "RECONCILED_NOT_APPLIED":
		return nil
	default:
		return oaApprovalConflict
	}
}

func (a *App) oaApprovalSnapshot(ctx context.Context, id, owner string) (M, error) {
	var state string
	var receipt int64
	var expiry time.Time
	var requested *time.Time
	e := a.DB.QueryRow(ctx, `SELECT
 CASE WHEN status IN ('PENDING_APPROVAL','QUEUED','LEASED') AND expires<=now() THEN 'EXPIRED' ELSE status END,
 coalesce(receipt,0),expires,oa_reconciliation_requested_at FROM calls WHERE id=$1 AND instance=$2`, id, owner).
		Scan(&state, &receipt, &expiry, &requested)
	if e != nil {
		return nil, unavailable
	}
	data := M{"invocation_id": id, "status": state, "expires_at": expiry}
	if receipt > 0 {
		data["receipt_id"] = receipt
	}
	if requested != nil {
		data["reconciliation_requested_at"] = requested
	}
	return data, nil
}

func (a *App) qwenPawOAAction(ctx context.Context, s State, p Identity, r Release, name, order string, in Input) (M, error) {
	id, e := a.workloadApprovalID(ctx, s, p, r, in)
	if e != nil {
		return nil, e
	}
	_, grant, _, _ := s.permit(p.ID, r.key(), "invoke", "", time.Now().Unix())
	if !a.stillAllowed(ctx, p, r, grant, s.PolicyID) {
		return nil, denied
	}
	switch name {
	case oaTimelineTool:
		events, e := a.oaTimeline(ctx, id)
		return M{"invocation_id": id, "work_order_id": order, "events": events}, e
	case oaWithdrawTool:
		// The same ledger row and fence arbitrate withdrawal and dispatch.
		_, e = a.DB.Exec(ctx, `WITH changed AS (
 UPDATE calls SET status='WITHDRAWN',fence=fence+1
 WHERE id=$1 AND instance=$2 AND expires>now() AND status IN ('PENDING_APPROVAL','QUEUED','LEASED')
 RETURNING id) INSERT INTO events(actor,action,target,detail)
 SELECT $2,'oa.withdrawn',id,'{}'::jsonb FROM changed`, id, p.ID)
	case oaReconcileTool:
		_, e = a.DB.Exec(ctx, `WITH changed AS (
 UPDATE calls SET oa_reconciliation_requested_at=now()
 WHERE id=$1 AND instance=$2 AND status='UNKNOWN' AND oa_reconciliation_requested_at IS NULL
 RETURNING id) INSERT INTO events(actor,action,target,detail)
 SELECT $2,'oa.reconciliation_requested',id,'{}'::jsonb FROM changed`, id, p.ID)
	case oaStatusTool:
		if _, e = a.status(ctx, p, id); e != nil {
			return nil, e
		}
	}
	if e != nil {
		return nil, unavailable
	}
	data, e := a.oaApprovalSnapshot(ctx, id, p.ID)
	if e != nil {
		return nil, e
	}
	if name == oaWithdrawTool && data["status"] != "WITHDRAWN" ||
		name == oaReconcileTool && data["reconciliation_requested_at"] == nil {
		return nil, oaApprovalConflict
	}
	return data, nil
}

func (a *App) oaTimeline(ctx context.Context, id string) ([]M, error) {
	rows, e := a.DB.Query(ctx, `SELECT event,at FROM (
 SELECT seq,at,CASE
  WHEN action='PENDING_APPROVAL' THEN 'SUBMITTED'
  WHEN action='approve' THEN 'APPROVED'
  WHEN action='reject' THEN 'REJECTED'
  WHEN action='dispatch.started' THEN 'EXECUTION_STARTED'
  WHEN action='result' AND detail->>'status'='SUCCESS' THEN 'RECEIPT_RECORDED'
  WHEN action IN ('result','dispatch.expired') AND detail->>'status'='UNKNOWN' THEN 'OUTCOME_UNKNOWN'
  WHEN action='oa.reconciliation_requested' THEN 'RECONCILIATION_REQUESTED'
  WHEN action='reconciled' AND detail->>'status'='RECONCILED_NOT_APPLIED' THEN 'RECONCILED_NOT_APPLIED'
  WHEN action='reconciled' THEN 'RECONCILED_APPLIED'
  WHEN action='oa.withdrawn' THEN 'WITHDRAWN'
 END AS event FROM events WHERE target=$1
 ) timeline WHERE event IS NOT NULL ORDER BY seq LIMIT 16`, id)
	if e != nil {
		return nil, unavailable
	}
	defer rows.Close()
	events := []M{}
	for rows.Next() {
		var name string
		var at time.Time
		if rows.Scan(&name, &at) != nil {
			return nil, unavailable
		}
		events = append(events, M{"event": name, "at": at})
	}
	if rows.Err() != nil {
		return nil, unavailable
	}
	return events, nil
}
