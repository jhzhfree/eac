package pilot

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

const healthSchema = `CREATE TABLE IF NOT EXISTS eac_lease_health(
 scope text PRIMARY KEY, zone text NOT NULL, checked timestamptz NOT NULL,
 last_success timestamptz, failures bigint NOT NULL DEFAULT 0,
 cycles bigint NOT NULL DEFAULT 0, compensated bigint NOT NULL DEFAULT 0,
 inventory_enabled boolean NOT NULL);`

type leaseCycle struct {
	failed bool
	added  int
}

func (a *App) recordLeaseCycle(ctx context.Context, c leaseCycle) {
	b := a.bao
	db := a.DB
	scope := digest([]string{"lease-file-v1", b.cfg.Endpoint, a.Backend.Environment, a.Backend.Zone})
	if b.database != nil {
		db = b.database.db
		scope = b.database.scope
	}
	if db == nil || ctx.Err() != nil {
		return
	}
	limit, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var failures int64
	err := db.QueryRow(limit, `INSERT INTO eac_lease_health AS h(scope,zone,checked,last_success,failures,cycles,compensated,inventory_enabled)
 VALUES($1,$2,clock_timestamp(),CASE WHEN $3 THEN NULL ELSE clock_timestamp() END,CASE WHEN $3 THEN 1 ELSE 0 END,1,$4,$5)
 ON CONFLICT(scope) DO UPDATE SET checked=excluded.checked,cycles=h.cycles+1,
 inventory_enabled=excluded.inventory_enabled,compensated=h.compensated+excluded.compensated,
 last_success=coalesce(excluded.last_success,h.last_success),failures=CASE WHEN $3 THEN h.failures+1 ELSE 0 END
 RETURNING failures`, scope, a.Backend.Zone, c.failed, c.added, len(b.cfg.Reconcile) > 0).Scan(&failures)
	if err != nil {
		log.Print("credential.monitor.failed")
	} else if failures >= 3 {
		log.Print("credential.reconcile.alert")
	}
}

// leaseHealth is restricted to global operations and audit roles. No lease
// identifier, encrypted payload, service token or customer data is returned.
func (a *App) leaseHealth(ctx context.Context) (json.RawMessage, error) {
	var v json.RawMessage
	e := a.DB.QueryRow(ctx, `WITH q AS (
 SELECT scope,count(*) AS outstanding,count(*) FILTER(WHERE attempts>0) AS retries,
 count(*) FILTER(WHERE due<=now()) AS overdue,coalesce(max(extract(epoch FROM now()-created))::int,0) AS age
 FROM eac_lease GROUP BY scope)
 SELECT coalesce(jsonb_agg(jsonb_build_object(
 'scope',left(coalesce(h.scope,q.scope),12),'zone',h.zone,'checked',h.checked,'lastSuccess',h.last_success,
 'stale',h.checked IS NULL OR h.checked<now()-interval '60 seconds','cycles',h.cycles,
 'inventoryEnabled',h.inventory_enabled,'consecutiveFailures',h.failures,'compensated',h.compensated,
 'outstanding',coalesce(q.outstanding,0),'retries',coalesce(q.retries,0),
 'overdue',coalesce(q.overdue,0),'oldestSeconds',coalesce(q.age,0)) ORDER BY h.zone),'[]')
 FROM eac_lease_health h FULL JOIN q USING(scope)`).Scan(&v)
	return v, e
}
