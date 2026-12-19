package pilot

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/jhzhfree/eac/internal/contract"
)

// Manual intervention controls the lookup schedule only. It can neither
// acknowledge delivery nor authorize a replay without receiver evidence.
func (a *App) resolveReceipt(r *http.Request, u Actor) (M, error) {
	if u.Role != "operator" || r.Method != "POST" {
		return nil, denied
	}
	var b struct {
		Notice, Channel, Action, Reason string
		Version                         *int64
	}
	raw, e := io.ReadAll(r.Body)
	if e != nil || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &b) != nil || len(b.Notice) != 36 || !valid(b.Channel) || b.Version == nil || *b.Version < 0 || strings.TrimSpace(b.Reason) == "" || len(b.Reason) > 160 {
		return nil, invalid
	}
	if b.Action != "hold" && b.Action != "recheck" {
		return nil, invalid
	}
	tag, e := a.DB.Exec(r.Context(), `WITH candidate AS (
 SELECT d.notice,d.channel,d.receipt_state FROM eac_delivery d JOIN eac_notice n ON n.id=d.notice
 WHERE d.notice::text=$1 AND d.channel=$2 AND d.receipt_version=$3 AND d.owner=''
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
 'previous',previous,'action',$5::text,'reason',$7::text,'version',receipt_version) FROM changed`,
		b.Notice, b.Channel, *b.Version, a.scope(u), b.Action, u.ID, b.Reason)
	if e != nil {
		return nil, unavailable
	}
	if tag.RowsAffected() != 1 {
		return nil, conflict
	}
	return M{"action": b.Action, "version": *b.Version + 1}, nil
}
