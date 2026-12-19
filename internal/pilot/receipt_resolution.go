package pilot

import (
	"bytes"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
)

type receiptTarget struct {
	Notice, Channel string
	Version         *int64
}

// Manual intervention controls the lookup schedule only. It can neither
// acknowledge delivery nor authorize a replay without receiver evidence.
func (a *App) resolveReceipt(r *http.Request, u Actor) (M, error) {
	if u.Role != "operator" || r.Method != "POST" {
		return nil, denied
	}
	var b struct {
		Items          []receiptTarget
		Action, Reason string
	}
	raw, e := io.ReadAll(r.Body)
	if e != nil || !contract.Unique(raw, false) {
		return nil, invalid
	}
	batch := r.URL.Path == "/admin/v1/deliveries/resolve-batch"
	if batch {
		if decode(bytes.NewReader(raw), &b) != nil {
			return nil, invalid
		}
	} else {
		var one struct {
			receiptTarget
			Action, Reason string
		}
		if decode(bytes.NewReader(raw), &one) != nil {
			return nil, invalid
		}
		b.Items, b.Action, b.Reason = []receiptTarget{one.receiptTarget}, one.Action, one.Reason
	}
	if len(b.Items) == 0 || len(b.Items) > 50 || len(b.Reason) > 160 || strings.TrimSpace(b.Reason) == "" || b.Action != "hold" && b.Action != "recheck" {
		return nil, invalid
	}
	// All callers acquire row locks in the same order, including overlapping batches.
	sort.Slice(b.Items, func(i, j int) bool {
		x, y := b.Items[i], b.Items[j]
		if x.Notice == y.Notice {
			return x.Channel < y.Channel
		}
		return x.Notice < y.Notice
	})
	for i, x := range b.Items {
		var id pgtype.UUID
		if id.Scan(x.Notice) != nil || id.String() != x.Notice || !valid(x.Channel) || x.Version == nil || *x.Version < 0 || i > 0 && b.Items[i-1].Notice == x.Notice && b.Items[i-1].Channel == x.Channel {
			return nil, invalid
		}
	}
	ctx := r.Context()
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return nil, unavailable
	}
	defer tx.Rollback(ctx)
	group := iam.ID()
	for _, x := range b.Items {
		tag, e := tx.Exec(ctx, `WITH candidate AS (
 SELECT d.notice,d.channel,d.receipt_state FROM eac_delivery d JOIN eac_notice n ON n.id=d.notice
 WHERE d.notice=$1 AND d.channel=$2 AND d.receipt_version=$3 AND d.owner=''
 AND ($4='' OR n.system=$4)
 AND (d.receipt_state IN ('mismatch','unavailable') OR (d.receipt_state='held' AND $5='recheck'))
 FOR UPDATE OF d), changed AS (
 UPDATE eac_delivery d SET receipt_version=receipt_version+1,
 receipt_state=CASE WHEN $5='hold' THEN 'held' ELSE 'checking' END,
 receipt_due=CASE WHEN $5='recheck' THEN clock_timestamp() END
 FROM candidate c WHERE c.notice=d.notice AND c.channel=d.channel
 RETURNING d.notice,d.channel,c.receipt_state AS previous,d.receipt_version)
 INSERT INTO events(actor,action,target,detail)
 SELECT $6,'contract.receipt.resolve',notice::text,jsonb_build_object('channel',channel,
 'batch',$8::text,'previous',previous,'action',$5::text,'reason',$7::text,'version',receipt_version) FROM changed`,
			x.Notice, x.Channel, *x.Version, a.scope(u), b.Action, u.ID, b.Reason, group)
		if e != nil {
			return nil, unavailable
		}
		if tag.RowsAffected() != 1 {
			return nil, conflict
		}
	}
	if tx.Commit(ctx) != nil {
		return nil, unavailable
	}
	if batch {
		return M{"action": b.Action, "batch": group, "count": len(b.Items)}, nil
	}
	return M{"action": b.Action, "version": *b.Items[0].Version + 1}, nil
}
