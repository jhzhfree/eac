package pilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
)

func checkNotice(t *testing.T, a *App, h http.Handler, author string) {
	t.Helper()
	reviewer, foreign, user := iam.ID(), iam.ID(), iam.ID()
	a.Operators[reviewer] = Actor{"review", "reviewer"}
	a.Operators[foreign] = Actor{"elsewhere", "operator"}
	a.Operators[user] = Actor{"unrelated", "user"}
	a.Users = map[string]string{"elsewhere": "operator@another"}
	type inbox struct {
		Items  []struct{ ID, Kind, Risk string }
		Unread int
	}
	call := func(token, id string, want int) inbox {
		t.Helper()
		method, body := "GET", ""
		if id != "" {
			method, body = "POST", `{"id":"`+id+`"}`
		}
		req := httptest.NewRequest(method, "/admin/v1/notifications", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var v inbox
		if rec.Code != want || json.Unmarshal(rec.Body.Bytes(), &v) != nil || strings.Contains(rec.Body.String(), "audience") {
			t.Fatal("notification", rec.Code, rec.Body.String())
		}
		return v
	}
	first := call(author, "", 200)
	if first.Unread != 1 || len(first.Items) != 1 || first.Items[0].Kind != "quarantine" || first.Items[0].Risk != "breaking" {
		t.Fatal(first)
	}
	id := first.Items[0].ID
	for _, token := range []string{user, foreign} {
		if got := call(token, "", 200); len(got.Items) != 0 {
			t.Fatal("exposure")
		}
		call(token, id, 403)
	}
	call(author, id, 200)
	call(author, id, 200)
	if call(author, "", 200).Unread != 0 || call(reviewer, "", 200).Unread != 1 {
		t.Fatal("read marker")
	}
	var n int
	if e := a.DB.QueryRow(t.Context(), "SELECT count(*) FROM events WHERE action='contract.ack' AND target=$1", id).Scan(&n); e != nil || n != 1 {
		t.Fatal("ack audit", n, e)
	}
}
