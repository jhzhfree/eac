package pilot

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
)

// Rekey migrates one bounded page while writers are drained, preserving associated data.
// Stop on an unknown key instead of dropping any encrypted material.
func (a *App) Rekey(ctx context.Context, after string) (string, error) {
	if len(a.PreviousKey) < 32 || a.PreviousKey == a.StorageKey || len(a.StorageKey) < 32 {
		return "", invalid
	}
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	var gated bool
	if tx.QueryRow(ctx, "SELECT NOT ready FROM eac_guard WHERE id=1 FOR UPDATE").Scan(&gated) != nil || !gated {
		return "", denied
	}
	convert := func(id string, b []byte) ([]byte, error) {
		if b == nil {
			return nil, nil
		}
		var raw json.RawMessage
		if e := a.open(id, b, &raw); e != nil {
			return nil, e
		}
		return a.seal(id, raw)
	}
	rows, e := tx.Query(ctx, "SELECT id,sealed,result_data FROM calls WHERE id>$1 AND (sealed IS NOT NULL OR result_data IS NOT NULL) ORDER BY id LIMIT 100 FOR UPDATE", after)
	if e != nil {
		return "", e
	}
	type record struct {
		ID              string
		Payload, Result []byte
	}
	page, e := pgx.CollectRows(rows, pgx.RowToStructByPos[record])
	if e != nil {
		return "", e
	}
	next := ""
	for _, v := range page {
		p, e := convert(v.ID, v.Payload)
		if e != nil {
			return "", e
		}
		r, e := convert("result/"+v.ID, v.Result)
		if e != nil {
			return "", e
		}
		if _, e = tx.Exec(ctx, "UPDATE calls SET sealed=$1,result_data=$2 WHERE id=$3", p, r, v.ID); e != nil {
			return "", e
		}
		next = v.ID
	}
	if next == "" {
		var tokens int
		if e = tx.QueryRow(ctx, "SELECT count(*) FROM eac_connection WHERE token IS NOT NULL").Scan(&tokens); e != nil {
			return "", e
		}
		if tokens > 0 {
			var old []byte
			if tokens != 1 || !a.OAuth.Valid() || tx.QueryRow(ctx, "SELECT token FROM eac_connection WHERE account=$1 AND token IS NOT NULL FOR UPDATE", a.OAuth.Account).Scan(&old) != nil {
				return "", denied
			}
			blob, e := convert(a.connectionAD(), old)
			if e != nil {
				return "", e
			}
			if _, e = tx.Exec(ctx, "UPDATE eac_connection SET token=$1 WHERE account=$2", blob, a.OAuth.Account); e != nil {
				return "", e
			}
		}
		if _, e = tx.Exec(ctx, "INSERT INTO events(actor,action,target,detail) VALUES(current_user,'storage.rotated','keyring','{}')"); e != nil {
			return "", e
		}
	}
	return next, tx.Commit(ctx)
}
