package pilot

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jhzhfree/eac/internal/iam"
)

// Audience membership is frozen with the event. System and role restrictions
// are evaluated again both at delivery and at acknowledgement.
type audience map[string]bool

func (to audience) add(g Subscription) {
	if g.Author != "" {
		to[iam.Hash(g.Author)] = true
	}
	if g.Delegate != "" {
		to[iam.Hash(g.Delegate)] = true
	}
}
func (a *App) notifyContract(ctx context.Context, tx pgx.Tx, old Release, next, kind, risk string, to audience) error {
	if old.Author != "" {
		to[iam.Hash(old.Author)] = true
	}
	var id string
	e := tx.QueryRow(ctx, `INSERT INTO eac_notice(system,kind,tool,previous,revision,risk,audience)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id::text`, old.System, kind, old.key(), old.ID, next, risk, to).Scan(&id)
	if e != nil {
		return e
	}
	for name, c := range a.channels {
		if c.System == old.System {
			mode := ""
			if c.ReceiptPath != "" {
				mode = "ready"
			}
			if _, e = tx.Exec(ctx, "INSERT INTO eac_delivery(notice,channel,pin,receipt_state) VALUES($1,$2,$3,$4)", id, name, digest(c), mode); e != nil {
				return e
			}
		}
	}
	return nil
}

const visibleNotice = `(n.system=$1 OR $1='') AND ($2::boolean OR n.audience ? $3)`

func (a *App) notices(r *http.Request, u Actor) (M, error) {
	ctx := r.Context()
	reader := iam.Hash(u.ID)
	all := u.Role == "reviewer" || u.Role == "operator" || u.Role == "auditor"
	args := []any{a.scope(u), all, reader}
	if r.Method == http.MethodPost {
		var body struct {
			ID string `json:"id"`
		}
		if decode(r.Body, &body) != nil || len(body.ID) != 36 {
			return nil, invalid
		}
		tx, e := a.DB.Begin(ctx)
		if e != nil {
			return nil, unavailable
		}
		defer tx.Rollback(ctx)
		var visible bool
		if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM eac_notice n WHERE "+visibleNotice+" AND n.id::text=$4)", append(args, body.ID)...).Scan(&visible); e != nil {
			return nil, unavailable
		}
		if !visible {
			return nil, denied
		}
		tag, e := tx.Exec(ctx, "INSERT INTO eac_notice_read(notice,reader) VALUES($1,$2) ON CONFLICT DO NOTHING", body.ID, reader)
		if e != nil {
			return nil, unavailable
		}
		if tag.RowsAffected() == 1 {
			if _, e = tx.Exec(ctx, `INSERT INTO events(actor,action,target,detail) VALUES($1,'contract.ack',$2,'{}')`, u.ID, body.ID); e != nil {
				return nil, unavailable
			}
		}
		if tx.Commit(ctx) != nil {
			return nil, unavailable
		}
		return M{"ok": true}, nil
	}
	rows, e := a.DB.Query(ctx, `SELECT n.id::text,n.created,n.system,n.kind,n.tool,n.previous,n.revision,n.risk,
 a.notice IS NULL,count(*) FILTER(WHERE a.notice IS NULL) OVER()
 FROM eac_notice n LEFT JOIN eac_notice_read a ON a.notice=n.id AND a.reader=$3
 WHERE `+visibleNotice+` ORDER BY (a.notice IS NULL) DESC,n.created DESC,n.id LIMIT 50`, args...)
	if e != nil {
		return nil, unavailable
	}
	defer rows.Close()
	items := []M{}
	var unread int
	for rows.Next() {
		var id, system, kind, tool, previous, revision, risk string
		var at time.Time
		var fresh bool
		if rows.Scan(&id, &at, &system, &kind, &tool, &previous, &revision, &risk, &fresh, &unread) != nil {
			return nil, unavailable
		}
		items = append(items, M{"id": id, "at": at.UTC(), "system": system, "kind": kind, "tool": tool, "previous": previous, "revision": revision, "risk": risk, "unread": fresh})
	}
	if rows.Err() != nil {
		return nil, unavailable
	}
	return M{"items": items, "unread": unread}, nil
}
