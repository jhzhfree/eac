// Package inbox deduplicates authenticated EAC webhook deliveries in PostgreSQL.
package inbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const Schema = `CREATE TABLE IF NOT EXISTS eac_inbox(
 source text NOT NULL,notice uuid NOT NULL,payload_hash bytea NOT NULL,
 receipt uuid NOT NULL DEFAULT gen_random_uuid(),created timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(source,notice));`

type Ack struct {
	ID        string `json:"id"`
	Receipt   string `json:"receipt"`
	Duplicate bool   `json:"duplicate"`
}

// Accept must run after authentication. Bind source to a configured sender,
// not a request header. Apply only transactional effects using tx. For
// external effects enqueue a local outbox record in the same transaction.
func Accept(ctx context.Context, db *pgxpool.Pool, source, key string, body []byte, apply func(pgx.Tx) error) (Ack, error) {
	var msg struct {
		ID string `json:"id"`
	}
	if source == "" || len(key) != 36 || len(body) > 32768 || json.Unmarshal(body, &msg) != nil || msg.ID != key || apply == nil {
		return Ack{}, errors.New("invalid notification")
	}
	tx, e := db.Begin(ctx)
	if e != nil {
		return Ack{}, e
	}
	defer tx.Rollback(ctx)
	sum := sha256.Sum256(body)
	ack := Ack{ID: key}
	e = tx.QueryRow(ctx, `INSERT INTO eac_inbox(source,notice,payload_hash) VALUES($1,$2,$3)
 ON CONFLICT DO NOTHING RETURNING receipt::text`, source, key, sum[:]).Scan(&ack.Receipt)
	switch {
	case errors.Is(e, pgx.ErrNoRows):
		ack.Duplicate = true
		e = tx.QueryRow(ctx, `SELECT receipt::text FROM eac_inbox WHERE source=$1 AND notice=$2 AND payload_hash=$3`, source, key, sum[:]).Scan(&ack.Receipt)
	case e == nil:
		e = apply(tx)
	}
	if e != nil {
		return Ack{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return Ack{}, e
	}
	return ack, nil
}

// Lookup reads the original receipt for a previously authenticated sender.
// Only found=false with a nil error permits returning a notice-bound 404.
func Lookup(ctx context.Context, db *pgxpool.Pool, source, id string) (Ack, bool, error) {
	if source == "" || len(id) != 36 {
		return Ack{}, false, errors.New("invalid notification")
	}
	ack := Ack{ID: id}
	e := db.QueryRow(ctx, "SELECT receipt::text FROM eac_inbox WHERE source=$1 AND notice=$2", source, id).Scan(&ack.Receipt)
	if errors.Is(e, pgx.ErrNoRows) {
		return Ack{}, false, nil
	}
	if e != nil {
		return Ack{}, false, e
	}
	return ack, true, nil
}
