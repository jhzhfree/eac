package pilot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
)

// Only an authenticated, notice-bound negative reply permits replay. A generic
// 404 (including a broken route) cannot establish absence of a business effect.
func (c *deliveryChannel) lookupReceipt(ctx context.Context, id, previous string) (string, string) {
	token, e := tokenFile(c.TokenFile)
	if e != nil {
		return "unavailable", ""
	}
	req, e := http.NewRequestWithContext(ctx, "GET", c.backend.Endpoint+c.ReceiptPath+"/"+id, nil)
	if e != nil {
		return "unavailable", ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, e := c.backend.Execute(req)
	if e != nil {
		return "unavailable", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		var missing struct {
			ID      string
			Missing bool
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, 4097))
		if e == nil && len(raw) <= 4096 && contract.Unique(raw, false) && decode(bytes.NewReader(raw), &missing) == nil && missing.ID == id && missing.Missing {
			if previous != "" {
				return "mismatch", ""
			}
			return "missing", ""
		}
	}
	if resp.StatusCode != 200 {
		return "unavailable", ""
	}
	_, hash := verifyReceipt(resp.Body, id)
	if hash == "" || previous != "" && hash != previous {
		return "mismatch", ""
	}
	if previous == "" {
		return "recovered", hash
	}
	return "matched", hash
}

func (a *App) checkReceipt(ctx context.Context) (bool, error) {
	owner := iam.ID()
	var id, channel, pin, old, system string
	e := a.DB.QueryRow(ctx, `WITH pick AS (
 SELECT notice,channel FROM eac_delivery WHERE receipt_due<=now()
 ORDER BY receipt_due,notice,channel LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE eac_delivery d SET owner=$1,receipt_version=d.receipt_version+1,receipt_due=clock_timestamp()+interval '30 seconds'
 FROM pick p,eac_notice n WHERE d.notice=p.notice AND d.channel=p.channel AND n.id=d.notice
 RETURNING d.notice::text,d.channel,d.pin,coalesce(d.receipt_hash,''),n.system`, owner).Scan(&id, &channel, &pin, &old, &system)
	if errors.Is(e, pgx.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, unavailable
	}
	state, hash := "unavailable", ""
	if c := a.channels[channel]; c != nil && c.ReceiptPath != "" && c.System == system && digest(c) == pin {
		state, hash = c.lookupReceipt(ctx, id, old)
	}
	// Fence late workers. Reconcile the original outbox row and audit atomically.
	const record = `WITH checked AS (
 UPDATE eac_delivery SET receipt_state=$4,owner='',receipt_checked=clock_timestamp(),
 receipt_due=CASE WHEN $4 IN ('unavailable','mismatch') THEN clock_timestamp()+interval '5 minutes' END,
 sent=CASE WHEN $4='recovered' THEN clock_timestamp() ELSE sent END,
 receipt_hash=CASE WHEN $4='recovered' THEN $5 ELSE receipt_hash END,
 confirmation=CASE WHEN $4='recovered' THEN 'recovered' ELSE confirmation END
 WHERE notice=$1 AND channel=$2 AND owner=$3
 RETURNING notice,channel,receipt_state,generation)
 INSERT INTO events(actor,action,target,detail)
 SELECT 'system','contract.receipt',notice::text,jsonb_build_object('channel',channel,'state',receipt_state,'generation',generation) FROM checked`
	tag, e := a.DB.Exec(ctx, record, id, channel, owner, state, hash)
	var pgErr *pgconn.PgError
	if errors.As(e, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "eac_delivery_receipt" {
		// One receiver receipt cannot acknowledge two different notices.
		tag, e = a.DB.Exec(ctx, record, id, channel, owner, "mismatch", "")
	}
	if e != nil || tag.RowsAffected() != 1 {
		return false, unavailable
	}
	return true, nil
}
func (a *App) runReceiptChecks(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for range 8 {
			if !a.openGate(ctx) {
				break
			}
			limit, cancel := context.WithTimeout(ctx, 10*time.Second)
			more, e := a.checkReceipt(limit)
			cancel()
			if e != nil {
				log.Print("contract.receipt.failed")
				break
			}
			if !more {
				break
			}
		}
	}
}
