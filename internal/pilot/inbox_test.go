package pilot

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestIAMInbox(t *testing.T) {
	a := App{DB: isolatedDB(t)}
	h := a.Handler("")
	key := strings.Repeat("a", 48)
	get := func(token, q string, status int) map[string]int {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/internal/iam/inbox"+q, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		h.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code, status)
		}
		var v map[string]int
		if status == 200 && (json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v) != 2) {
			t.Fatal("invalid counters")
		}
		return v
	}
	get(key, "", 404)
	a.InboxTokenFile = t.TempDir() + "/token"
	get(key, "", 503)
	save := func(s string) {
		if err := os.WriteFile(a.InboxTokenFile, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("short")
	get("short", "", 503)
	save(key)
	get("", "", 401)
	get(key, "?scope=all", 400)
	if c := get(key, "", 200); c["pending"] != 0 || c["urgent"] != 0 {
		t.Fatal(c)
	}
	_, err := a.DB.Exec(t.Context(), `INSERT INTO calls(id,status,sealed,expires)
 SELECT id,status,body::bytea,now()+minutes*interval '1 minute'
 FROM (VALUES ('first','PENDING_APPROVAL','x',2),('later','PENDING_APPROVAL','x',9),
 ('done','QUEUED','x',2),('expired','PENDING_APPROVAL','x',-1),('empty','PENDING_APPROVAL',NULL,1)) v(id,status,body,minutes)`)
	if err != nil {
		t.Fatal(err)
	}
	save(key + "b")
	get(key, "", 401)
	if c := get(key+"b", "", 200); c["pending"] != 2 || c["urgent"] != 1 {
		t.Fatal(c)
	}
}
