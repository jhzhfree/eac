package pilot

import (
	"context"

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
