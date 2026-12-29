package pilot

import (
	"context"
	"crypto/subtle"
	"net/http"
	"path/filepath"
	"time"
)

// The deployment is the scope. Neither caller identity nor a query string
// can select a different instance, tenant, reviewer or tool.
func (a *App) iamInbox(w http.ResponseWriter, r *http.Request) {
	if a.InboxTokenFile == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.ForceQuery {
		w.WriteHeader(400)
		return
	}
	if !filepath.IsAbs(a.InboxTokenFile) {
		w.WriteHeader(503)
		return
	}
	token, err := tokenFile(a.InboxTokenFile)
	if err != nil || len(token) < 32 {
		w.WriteHeader(503)
		return
	}
	if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
		w.WriteHeader(401)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	var pending, urgent int64
	err = a.DB.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE expires<=statement_timestamp()+interval '5 minutes')
 FROM calls WHERE status='PENDING_APPROVAL' AND sealed IS NOT NULL AND expires>statement_timestamp()`).Scan(&pending, &urgent)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	write(w, 200, M{"pending": pending, "urgent": urgent})
}
