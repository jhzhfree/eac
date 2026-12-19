package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/jhzhfree/eac/internal/contract"
)

// Only the original generation receives one automatic second round. Bind
// recovery to the original destination and audit in the same statement.
func (a *App) compensateDelivery(ctx context.Context) error {
	pins := map[string]string{}
	for name, c := range a.channels {
		pins[name] = digest(c)
	}
	_, e := a.DB.Exec(ctx, `WITH candidate AS (
 SELECT notice,channel FROM eac_delivery WHERE sent IS NULL AND attempts>=6
 AND receipt_state IN ('','missing') AND generation=0 AND due<=now()-interval '10 minutes'
 AND pin=($1::jsonb ->> channel)
 ORDER BY due,notice,channel LIMIT 1 FOR UPDATE SKIP LOCKED),
 reset AS (UPDATE eac_delivery d SET generation=1,owner='',attempts=0,due=clock_timestamp()
 FROM candidate c WHERE d.notice=c.notice AND d.channel=c.channel RETURNING d.notice,d.channel)
 INSERT INTO events(actor,action,target,detail)
 SELECT 'system','contract.compensate',notice::text,jsonb_build_object('channel',channel,'generation',1) FROM reset`, pins)
	if e != nil {
		return unavailable
	}
	return nil
}

func (a *App) deliveries(r *http.Request, u Actor) (M, error) {
	if u.Role != "operator" && (u.Role != "auditor" || r.Method != "GET") {
		return nil, denied
	}
	if r.URL.Path == "/admin/v1/deliveries/resolve" || r.URL.Path == "/admin/v1/deliveries/resolve-batch" {
		return a.resolveReceipt(r, u)
	}
	scope := a.scope(u)
	ctx := r.Context()
	if r.Method == "GET" {
		offset := 0
		if raw := r.URL.Query().Get("offset"); raw != "" {
			var e error
			offset, e = strconv.Atoi(raw)
			if e != nil || offset < 0 {
				return nil, invalid
			}
		}
		if status := r.URL.Query().Get("status"); status != "" {
			if status == "anomalies" {
				var records json.RawMessage
				e := a.DB.QueryRow(ctx, `SELECT coalesce(jsonb_agg(t),'[]') FROM (
 SELECT d.notice,d.channel,n.system,n.tool,n.revision,d.receipt_state AS "receiptState",d.receipt_checked AS "checkedAt",d.receipt_version AS version,d.owner='' AS idle
 FROM eac_delivery d JOIN eac_notice n ON n.id=d.notice
 WHERE (d.receipt_state IN ('mismatch','unavailable','held') OR d.receipt_due<now()-interval '1 minute') AND ($1='' OR n.system=$1)
 ORDER BY d.receipt_checked NULLS FIRST,d.notice,d.channel LIMIT 50 OFFSET $2) t`, scope, offset).Scan(&records)
				if e != nil {
					return nil, unavailable
				}
				return M{"items": records}, nil
			}
			if status != "sent" {
				return nil, invalid
			}
			var records json.RawMessage
			e := a.DB.QueryRow(ctx, `SELECT coalesce(jsonb_agg(t),'[]') FROM (
 SELECT d.notice,d.channel,n.system,n.tool,n.revision,d.sent,d.generation,d.receipt_state AS "receiptState",d.receipt_checked AS "checkedAt",
 coalesce(d.confirmation,'legacy') AS confirmation,d.receipt_hash AS "receiptHash"
 FROM eac_delivery d JOIN eac_notice n ON n.id=d.notice
 WHERE d.sent IS NOT NULL AND ($1='' OR n.system=$1)
 ORDER BY d.sent DESC,d.notice,d.channel LIMIT 50 OFFSET $2) t`, scope, offset).Scan(&records)
			if e != nil {
				return nil, unavailable
			}
			return M{"items": records}, nil
		}
		var items json.RawMessage
		e := a.DB.QueryRow(ctx, `SELECT coalesce(jsonb_agg(t),'[]') FROM (
 SELECT d.notice,d.channel,n.system,n.tool,n.revision,d.attempts,d.generation,d.due,d.receipt_state AS "receiptState"
 FROM eac_delivery d JOIN eac_notice n ON n.id=d.notice
 WHERE d.sent IS NULL AND d.attempts>=6 AND d.due<=now() AND ($1='' OR n.system=$1)
 ORDER BY d.due,d.notice,d.channel LIMIT 50 OFFSET $2) t`, scope, offset).Scan(&items)
		if e != nil {
			return nil, unavailable
		}
		return M{"items": items}, nil
	}
	var b struct {
		Notice, Channel, Reason string
		Generation              *int64
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &b) != nil || len(b.Notice) != 36 || !valid(b.Channel) || b.Generation == nil || *b.Generation < 0 || len(b.Reason) > 160 || strings.TrimSpace(b.Reason) == "" {
		return nil, invalid
	}
	ch := a.channels[b.Channel]
	if ch == nil || scope != "" && scope != ch.System {
		return nil, denied
	}
	tag, e := a.DB.Exec(ctx, `WITH reset AS (
 UPDATE eac_delivery d SET generation=generation+1,attempts=0,owner='',due=clock_timestamp()
 FROM eac_notice n WHERE n.id=d.notice AND n.system=$1 AND d.notice::text=$2
 AND d.channel=$3 AND d.pin=$4 AND d.generation=$5 AND d.sent IS NULL
 AND d.receipt_state IN ('','missing') AND d.attempts>=6 AND d.due<=clock_timestamp() RETURNING d.notice,d.channel,d.generation)
 INSERT INTO events(actor,action,target,detail)
 SELECT $6,'contract.redeliver',notice::text,jsonb_build_object('channel',channel,'generation',generation,'reason',$7::text)
 FROM reset`, ch.System, b.Notice, b.Channel, digest(ch), *b.Generation, u.ID, b.Reason)
	if e != nil {
		return nil, unavailable
	}
	if tag.RowsAffected() != 1 {
		return nil, conflict
	}
	return M{"queued": true}, nil
}
