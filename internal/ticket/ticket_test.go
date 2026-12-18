package ticket

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccountIsolation(t *testing.T) {
	token := strings.Repeat("a", 48)
	s := Service{Accounts: map[string]Account{"ro": {token, "p", false}}}
	for _, tc := range []struct {
		method, auth string
		status       int
	}{{"GET", "unknown", 401}, {"GET", token, 403}, {"POST", token, 403}} {
		r := httptest.NewRequest(tc.method, "/tickets?project=other", nil)
		r.Header.Set("Authorization", "Bearer "+tc.auth)
		r.Header.Set("X-Account", "ro")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(w.Code)
		}
	}
}
