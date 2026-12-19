package pilot

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"path/filepath"
	"time"
)

// Export only fixed aggregate series. Avoid scanning the calls and audit
// histories or exposing tenant-controlled labels on every scrape.
func (a *App) metrics(w http.ResponseWriter, r *http.Request) {
	if a.MetricsTokenFile == "" {
		http.NotFound(w, r)
		return
	}
	if !filepath.IsAbs(a.MetricsTokenFile) {
		w.WriteHeader(503)
		return
	}
	key, e := tokenFile(a.MetricsTokenFile)
	if e != nil {
		w.WriteHeader(503)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
		w.WriteHeader(401)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	var queue, overdue, retries, stale, failed, compensated, dead, delayed, anomalies int64
	e = a.DB.QueryRow(ctx, `SELECT * FROM
 (SELECT count(*),count(*) FILTER(WHERE due<now()-interval '30 seconds'),count(*) FILTER(WHERE attempts>=3) FROM eac_lease) q,
 (SELECT count(*) FILTER(WHERE checked<now()-interval '60 seconds'),count(*) FILTER(WHERE failures>=3),coalesce(sum(compensated),0)::bigint FROM eac_lease_health) h,
 (SELECT count(*) FILTER(WHERE attempts>=6 AND due<now()),count(*) FILTER(WHERE due<now()-interval '1 minute') FROM eac_delivery WHERE sent IS NULL) d,
 (SELECT count(*) FROM eac_delivery WHERE receipt_state IN ('mismatch','unavailable','held') OR receipt_due<now()-interval '1 minute') r`).Scan(&queue, &overdue, &retries, &stale, &failed, &compensated, &dead, &delayed, &anomalies)
	if e != nil {
		w.WriteHeader(503)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	for _, m := range []struct {
		name, help string
		value      int64
	}{
		{"lease_outstanding", "Queued lease revocations", queue},
		{"lease_overdue", "Revocations overdue by over 30 seconds", overdue},
		{"lease_retries", "Revocations attempted at least three times", retries},
		{"lease_stale", "Scopes without a check for over 60 seconds", stale},
		{"lease_failures", "Scopes with three consecutive failures or more", failed},
		{"lease_compensated", "Reconciled leases across current scope records", compensated},
		{"receipt_anomalies", "Mismatched, unavailable or overdue receipt checks", anomalies},
		{"delivery_failed", "Exhausted notification deliveries due for review", dead},
		{"delivery_delayed", "Deliveries overdue by over one minute", delayed},
	} {
		fmt.Fprintf(w, "# HELP eac_%[1]s %[2]s.\n# TYPE eac_%[1]s gauge\neac_%[1]s %[3]d\n", m.name, m.help, m.value)
	}
}
