package pilot

import (
	"context"
	"encoding/json"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// ProductionSchema separates the recovery gate from versioned business settings.
const ProductionSchema = `CREATE TABLE IF NOT EXISTS eac_guard(
 id integer PRIMARY KEY CHECK(id=1), ready boolean NOT NULL DEFAULT false,
 epoch text NOT NULL DEFAULT gen_random_uuid()::text, schema_version integer NOT NULL DEFAULT 1);
 INSERT INTO eac_guard(id) VALUES(1) ON CONFLICT DO NOTHING;
 CREATE INDEX IF NOT EXISTS eac_stale_calls ON calls(started) WHERE status='RUNNING';
 CREATE INDEX IF NOT EXISTS eac_trace ON events(target,seq);
 CREATE INDEX IF NOT EXISTS eac_result_expiry ON calls(result_until) WHERE result_data IS NOT NULL;`

// Migrate serializes additive DDL. Production operators open the gate separately.
func Migrate(ctx context.Context, db *pgxpool.Pool) error {
	tx, e := db.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(71475311);"+Schema+";"+StandardSchema+";"+ProductionSchema); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// RuntimeEpoch rejects privileged identities and read-only failover endpoints.
func RuntimeEpoch(ctx context.Context, db *pgxpool.Pool) (string, error) {
	var epoch string
	e := db.QueryRow(ctx, `SELECT epoch FROM eac_guard WHERE id=1 AND ready AND schema_version=1 AND NOT pg_is_in_recovery()
 AND current_setting('transaction_read_only')='off'
 AND NOT has_table_privilege('events','UPDATE,DELETE,TRUNCATE')
 AND NOT has_table_privilege('eac_guard','UPDATE,DELETE,TRUNCATE,INSERT')
 AND has_column_privilege('events','actor','INSERT')`).Scan(&epoch)
	return epoch, e
}
func (a *App) openGate(ctx context.Context) bool {
	if !a.Strict {
		return true
	}
	var ok bool
	return a.Epoch != "" && a.DB.QueryRow(ctx, "SELECT ready AND epoch=$1 AND schema_version=1 AND NOT pg_is_in_recovery() FROM eac_guard WHERE id=1", a.Epoch).Scan(&ok) == nil && ok
}

var keyClient = &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 32, MaxIdleConnsPerHost: 32, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (a *App) online(ctx context.Context) bool {
	if !a.Strict {
		return true
	}
	req, e := http.NewRequestWithContext(ctx, "GET", a.IDP+"/.well-known/jwks", nil)
	if e != nil {
		return false
	}
	resp, e := keyClient.Do(req)
	if e != nil {
		return false
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	var keys struct{ Keys []struct{ Kty, N, E string } }
	if e != nil || resp.StatusCode != 200 || len(raw) > 65536 || json.Unmarshal(raw, &keys) != nil {
		return false
	}
	for _, k := range keys.Keys {
		if k.Kty == "RSA" && k.N != "" && k.E != "" {
			return true
		}
	}
	return false
}

// Production verification cannot continue using an issuer key removed after a compromise.
func (a *App) verifier(ctx context.Context, client string, cached *oidc.IDTokenVerifier) *oidc.IDTokenVerifier {
	if !a.Strict {
		return cached
	}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, keyClient), a.IDP+"/.well-known/jwks")
	return oidc.NewVerifier(a.Issuer, keys, &oidc.Config{ClientID: client, SupportedSigningAlgs: []string{"RS256"}})
}
func (a *App) available(ctx context.Context) bool {
	if !a.openGate(ctx) {
		return false
	}
	return a.issuerAvailable(ctx)
}

func (a *App) issuerAvailable(ctx context.Context) bool {
	if a.online(ctx) {
		return true
	}
	if ok, e := a.Cache.SetNX(ctx, "idp-down:"+a.Epoch, "1", time.Minute).Result(); e == nil && ok {
		_ = a.event(ctx, "gateway", "identity.unavailable", "issuer", M{})
	}
	return false
}

// A runtime snapshot is immutable. Every lookup, including the final dispatch
// check, validates its random generation against the writable database.
type snapshot struct {
	stamp string
	state State
}

// Only requests already waiting for a connection may share a snapshot query.
// Seal the group before issuing SQL. A later request must observe any revocation
// committed after this query began. Per-request permit checks still run separately.
type snapshotRead struct {
	done            chan struct{}
	waiters         atomic.Int32
	leaderCancelled bool
	state           State
	err             error
}

func (a *App) runtimeState(ctx context.Context) (State, error) {
	if ctx.Err() != nil {
		return State{}, unavailable
	}
	retried := false
	for {
		group := a.pendingRead.Load()
		if group != nil && group.waiters.Add(1) <= 31 {
			select {
			case <-ctx.Done():
				return State{}, unavailable
			case <-group.done:
				if ctx.Err() != nil {
					return State{}, unavailable
				}
				// A disconnected leader cannot authorize anyone. A live
				// waiter may obtain a fresh read once, never retry an outage.
				if group.leaderCancelled && !retried {
					retried = true
					continue
				}
				return group.state, group.err
			}
		}
		next := &snapshotRead{done: make(chan struct{})}
		if !a.pendingRead.CompareAndSwap(group, next) {
			continue
		}
		conn, err := a.DB.Acquire(ctx)
		a.pendingRead.CompareAndSwap(next, nil)
		if err == nil {
			next.state, next.err = a.readSnapshot(ctx, conn)
			conn.Release()
		} else {
			next.err = unavailable
		}
		next.leaderCancelled = next.err != nil && ctx.Err() != nil
		close(next.done)
		return next.state, next.err
	}
}

func (a *App) readSnapshot(ctx context.Context, conn *pgxpool.Conn) (State, error) {
	cached := a.snapshot.Load()
	stamp := ""
	if cached != nil {
		stamp = cached.stamp
	}
	var next snapshot
	var data []byte
	const read = `SELECT generation::text, CASE WHEN generation::text<>$1 THEN data END FROM control WHERE id=1`
	query := read
	args := []any{stamp}
	if a.Strict {
		if a.Epoch == "" {
			return State{}, unavailable
		}
		// Bind the recovery fence and authorization snapshot to the same transaction snapshot.
		query += ` AND EXISTS (SELECT 1 FROM eac_guard WHERE id=1 AND ready AND epoch=$2 AND schema_version=1 AND NOT pg_is_in_recovery())`
		args = append(args, a.Epoch)
	}
	err := conn.QueryRow(ctx, query, args...).Scan(&next.stamp, &data)
	if err != nil {
		return State{}, unavailable
	}
	if cached != nil && cached.stamp == next.stamp {
		return cached.state, nil
	}
	if len(data) == 0 || json.Unmarshal(data, &next.state) != nil {
		return State{}, unavailable
	}
	next.state.evaluator = a.Evaluator
	a.snapshot.Store(&next)
	return next.state, nil
}
