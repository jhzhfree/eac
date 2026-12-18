package pilot

import (
	"context"
	"encoding/json"
	"github.com/redis/go-redis/v9"
	"net/url"
	"os"

	"golang.org/x/oauth2"
	"net/http"
	"net/http/httptest"

	"strings"
	"testing"
	"time"
)

func TestRefreshRevocationRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	db := isolatedDB(t)
	started := make(chan struct{})
	resume := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rotate" {
			close(started)
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"late","expires_in":3600,"token_type":"Bearer"}`))
		}
	}))
	defer server.Close()
	a := App{StorageKey: strings.Repeat("k", 32), Backend: &Backend{}, DB: db, OAuth: OAuthProfile{Account: "isolated", Token: server.URL + "/rotate", Revoke: server.URL + "/revoke"}, providerTransport: server.Client().Transport}
	blob, _ := a.seal(a.connectionAD(), oauth2.Token{AccessToken: "old", RefreshToken: "refresh", Expiry: time.Now().Add(-time.Hour)})
	_, e := db.Exec(ctx, "INSERT INTO eac_connection(account,generation,status,token) VALUES('isolated',1,'ACTIVE',$1) ON CONFLICT(account) DO UPDATE SET token=$1,status='ACTIVE',generation=1", blob)
	if e != nil {
		t.Fatal(e)
	}
	result := make(chan error, 1)
	go func() { _, err := a.businessToken(ctx); result <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("refresh timed out")
	}
	status := a.disconnect(ctx)
	close(resume)
	if status != "REVOKED" || <-result == nil {
		t.Fatal("revocation lost", status)
	}
	if _, e = a.businessToken(ctx); e == nil {
		t.Fatal("token resurrected")
	}
}

func TestBusinessCodeAndReplay(t *testing.T) {
	cache := os.Getenv("EAC_TEST_REDIS")
	if cache == "" {
		t.Skip("requires disposable test Redis")
	}
	ctx := t.Context()
	client := redis.NewClient(&redis.Options{Addr: cache})
	defer client.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code_verifier") == "" || r.FormValue("code") != "sample" {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"sample","refresh_token":"rotate","expires_in":3600,"token_type":"Bearer"}`))
	}))
	defer server.Close()
	a := App{StorageKey: strings.Repeat("k", 32), Backend: &Backend{}, DB: isolatedDB(t), Cache: client, Operators: map[string]Actor{"test": {ID: "operator", Role: "operator"}}, OAuth: OAuthProfile{Account: "isolated", ClientID: "test", Secret: "sample", Authorize: server.URL + "/auth", Token: server.URL + "/token", Revoke: server.URL + "/revoke"}, providerTransport: server.Client().Transport}
	r := httptest.NewRequest("POST", "/admin/v1/connections/authorize", nil)
	r.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	a.connection(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	var data struct{ URL string }
	if json.Unmarshal(w.Body.Bytes(), &data) != nil {
		t.Fatal("response")
	}
	u, e := url.Parse(data.URL)
	if e != nil || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("pkce")
	}
	callback := httptest.NewRequest("GET", "/admin/v1/connections/callback?code=sample&state="+u.Query().Get("state"), nil)
	callback.Header.Set("Authorization", "Bearer test")
	callback.AddCookie(w.Result().Cookies()[0])
	for _, status := range []int{303, 403} {
		w = httptest.NewRecorder()
		a.connection(w, callback)
		if w.Code != status {
			t.Fatal(w.Code, status)
		}
	}
	if token, e := a.businessToken(ctx); e != nil || token != "sample" {
		t.Fatal("exchange")
	}
}
func TestIdentityNamespace(t *testing.T) {
	a := App{Issuer: "https://directory.example", Backend: &Backend{Environment: "production"}, Users: map[string]string{"staff": "operator", "https://directory.example#staff": "reviewer"}}
	if a.role("staff") != "reviewer" {
		t.Fatal("issuer mapping")
	}
	a.Issuer = "https://other.example"
	if a.role("staff") != "" {
		t.Fatal("unbound issuer")
	}
}
