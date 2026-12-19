package pilot

import (
	"context"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/iam"
)

const leaseSchema = healthSchema + `CREATE TABLE IF NOT EXISTS eac_lease(
 scope text NOT NULL, ref text NOT NULL, payload bytea NOT NULL, owner text NOT NULL,
 due timestamptz NOT NULL, created timestamptz NOT NULL DEFAULT clock_timestamp(),
 attempts integer NOT NULL DEFAULT 0, PRIMARY KEY(scope,ref));
 CREATE INDEX IF NOT EXISTS eac_lease_due ON eac_lease(scope,due);`

type dbQueue struct {
	db    *pgxpool.Pool
	scope string
	codec *App
}

// ConfigureLeaseQueue selects the legacy volume or an encrypted database
// queue. Workers may use a dedicated login without control plane privileges.
func (a *App) ConfigureLeaseQueue() (func(), error) {
	dir, key, replica := os.Getenv("EAC_LEASE_DIR"), os.Getenv("EAC_LEASE_KEY_FILE"), os.Getenv("EAC_LEASE_REPLICA")
	noop := func() {}
	strict := os.Getenv("EAC_LEASE_STRICT_SYNC")
	mode := os.Getenv("EAC_LEASE_MODE")
	if strict != "" && strict != "true" && strict != "false" || strict == "true" && mode != "postgres" {
		return noop, invalid
	}
	switch mode {
	case "", "file":
		return noop, a.OpenReplicaQueue(dir, key, replica)
	case "postgres":
	default:
		return noop, invalid
	}
	if a.bao == nil || dir != "" || replica != "" || !filepath.IsAbs(key) || filepath.Clean(key) == filepath.Clean(a.bao.cfg.TokenFile) {
		return noop, invalid
	}
	secret, e := tokenFile(key)
	if e != nil || len(secret) < 32 {
		return noop, invalid
	}
	var cfg *pgxpool.Config
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if file := os.Getenv("EAC_LEASE_DSN_FILE"); file != "" {
		if !filepath.IsAbs(file) || filepath.Clean(file) == filepath.Clean(key) {
			return noop, invalid
		}
		dsn, e := tokenFile(file)
		if e != nil {
			return noop, invalid
		}
		u, e := url.Parse(dsn)
		if e != nil || u.Hostname() == "" || u.Scheme != "postgres" && u.Scheme != "postgresql" || a.Backend.Environment != "test" && (u.Query().Get("sslmode") != "verify-full" || u.Query().Get("target_session_attrs") != "read-write") {
			return noop, invalid
		}
		cfg, e = pgxpool.ParseConfig(dsn)
		if e != nil {
			return noop, invalid
		}
	} else if a.DB != nil {
		cfg = a.DB.Config()
	} else {
		return noop, invalid
	}
	// Keep the control pool free while the queue fails over. Validate both
	// newly dialed hosts and idle connections that may have been demoted.
	if strict == "true" {
		cfg.ConnConfig.RuntimeParams["synchronous_commit"] = "remote_apply"
	}
	cfg.ConnConfig.ValidateConnect = pgconn.ValidateConnectTargetSessionAttrsReadWrite
	cfg.ConnConfig.ConnectTimeout = 2 * time.Second
	cfg.MinConns = 0
	cfg.MaxConns = min(cfg.MaxConns, 8)
	cfg.PrepareConn = func(ctx context.Context, c *pgx.Conn) (bool, error) {
		var writable bool
		var protected bool
		err := c.QueryRow(ctx, `SELECT NOT pg_is_in_recovery() AND current_setting('transaction_read_only')='off',
 current_setting('synchronous_commit')='remote_apply' AND btrim(current_setting('synchronous_standby_names'))<>''`).Scan(&writable, &protected)
		if err != nil || !writable {
			return false, nil
		}
		if strict == "true" && !protected {
			return false, unavailable
		}
		return true, nil
	}
	db, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return noop, invalid
	}
	closeDB := db.Close
	var ready bool
	if db.QueryRow(ctx, `SELECT NOT pg_is_in_recovery() AND current_setting('transaction_read_only')='off' AND has_table_privilege('eac_lease','SELECT') AND has_table_privilege('eac_lease','INSERT') AND has_table_privilege('eac_lease','UPDATE') AND has_table_privilege('eac_lease','DELETE') AND has_table_privilege('eac_lease_health','INSERT') AND has_table_privilege('eac_lease_health','UPDATE') AND has_table_privilege('eac_lease_health','SELECT')`).Scan(&ready) != nil || !ready {
		closeDB()
		return noop, unavailable
	}
	a.bao.database = &dbQueue{db, digest([]string{"lease-db-v1", a.bao.cfg.Endpoint, a.Backend.Environment, a.Backend.Zone}), &App{StorageKey: secret}}
	return closeDB, nil
}

func (q *dbQueue) begin(ctx context.Context, issue bool) (pgx.Tx, error) {
	tx, e := q.db.Begin(ctx)
	if e != nil {
		return nil, unavailable
	}
	sql := "SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))"
	if !issue {
		sql = "SELECT pg_advisory_xact_lock(hashtextextended($1,0))"
	}
	if _, e = tx.Exec(ctx, sql, q.scope); e != nil {
		tx.Rollback(ctx)
		return nil, unavailable
	}
	return tx, nil
}

func (q *dbQueue) insert(ctx context.Context, tx pgx.Tx, id, owner string) (bool, error) {
	ref := digest(id)
	blob, e := q.codec.seal(q.scope+ref, id)
	if e != nil {
		return false, unavailable
	}
	tag, e := tx.Exec(ctx, `INSERT INTO eac_lease(scope,ref,payload,owner,due)
 VALUES($1,$2,$3,$4,clock_timestamp()+CASE WHEN $4='' THEN interval '0' ELSE interval '30 seconds' END)
 ON CONFLICT DO NOTHING`, q.scope, ref, blob, owner)
	return tag.RowsAffected() == 1, e
}

// A new owner token fences late acknowledgements, including after a crash.
func (q *dbQueue) finish(ctx context.Context, ref, owner string, confirmed bool) error {
	sql := "DELETE FROM eac_lease WHERE scope=$1 AND ref=$2 AND owner=$3"
	if !confirmed {
		sql = `UPDATE eac_lease SET owner='',attempts=attempts+1,
 due=clock_timestamp()+interval '5 seconds' * least(12,attempts+1)
 WHERE scope=$1 AND ref=$2 AND owner=$3`
	}
	tag, e := q.db.Exec(ctx, sql, q.scope, ref, owner)
	if e != nil {
		return unavailable
	}
	if tag.RowsAffected() != 1 {
		return conflict
	}
	return nil
}

func (b *baoClient) drainDB(ctx context.Context) (failed bool) {
	q := b.database
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for range 32 {
		owner := iam.ID()
		var ref, id string
		var blob []byte
		e := q.db.QueryRow(ctx, `WITH picked AS (SELECT ref FROM eac_lease WHERE scope=$1 AND due<=clock_timestamp()
 ORDER BY due,ref LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE eac_lease t SET owner=$2,due=clock_timestamp()+interval '15 seconds'
 FROM picked WHERE t.scope=$1 AND t.ref=picked.ref RETURNING t.ref,t.payload`, q.scope, owner).Scan(&ref, &blob)
		if errors.Is(e, pgx.ErrNoRows) {
			return
		}
		if e != nil {
			log.Print("credential.claim.failed")
			return true
		}
		ok := q.codec.open(q.scope+ref, blob, &id) == nil && digest(id) == ref && b.revoke(ctx, id)
		if q.finish(ctx, ref, owner, ok) != nil {
			log.Print("credential.ack.failed")
			return true
		}
		if !ok {
			failed = true
			log.Print("credential.revoke.pending")
		}
	}
	return failed
}

func (q *dbQueue) compensate(ctx context.Context, prefix string, keys []string) (int, error) {
	tx, e := q.begin(ctx, false)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	refs := make([]string, len(keys))
	ids := map[string]string{}
	for i, k := range keys {
		refs[i] = digest(prefix + k)
		ids[refs[i]] = prefix + k
	}
	rows, e := tx.Query(ctx, `SELECT DISTINCT ref FROM unnest($2::text[]) AS x(ref)
 WHERE NOT EXISTS(SELECT FROM eac_lease l WHERE l.scope=$1 AND l.ref=x.ref) LIMIT 9`, q.scope, refs)
	if e != nil {
		return 0, e
	}
	missing, e := pgx.CollectRows(rows, pgx.RowTo[string])
	if e != nil {
		return 0, e
	}
	n := 0
	for _, ref := range missing[:min(len(missing), 8)] {
		added, e := q.insert(ctx, tx, ids[ref], "")
		if e != nil {
			return 0, e
		}
		if added {
			n++
		}
	}
	if tx.Commit(ctx) != nil {
		return 0, unavailable
	}
	if len(missing) > 8 {
		return n, limited
	}
	return n, nil
}
