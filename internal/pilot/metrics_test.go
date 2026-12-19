package pilot

import (
	"github.com/jhzhfree/eac/internal/iam"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestScrape(t *testing.T) {
	a := App{DB: isolatedDB(t), Strict: true}
	h := a.Handler("")
	key := iam.ID()
	scrape := func(want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/metrics", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, want)
		}
		return w.Body.String()
	}
	scrape(404)
	a.MetricsTokenFile = t.TempDir() + "/token"
	scrape(503)
	save := func(k string) {
		if os.WriteFile(a.MetricsTokenFile, []byte(k), 0600) != nil {
			t.Fatal("write")
		}
	}
	save(iam.ID())
	scrape(401)
	save(key)
	if _, e := a.DB.Exec(t.Context(), `INSERT INTO eac_lease_health(scope,zone,checked,failures,inventory_enabled) VALUES('private','local',now()-interval '70 seconds',3,true)`); e != nil {
		t.Fatal(e)
	}
	body := scrape(200)
	if strings.Contains(body, "private") || strings.Contains(body, key) || !strings.Contains(body, "eac_lease_stale 1") || !strings.Contains(body, "eac_lease_failures 1") {
		t.Fatal("invalid metrics")
	}
	t.Log("\n" + body)
	save(iam.ID())
	scrape(401)
}
