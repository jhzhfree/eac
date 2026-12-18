package pilot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"golang.org/x/oauth2"
)

// OAuthProfile is a deployment-approved business account, independent from login.
type OAuthProfile struct {
	Account, ClientID, Secret, Authorize, Token, Revoke string
	Scopes                                              []string
}

const brokerSchema = `CREATE TABLE IF NOT EXISTS eac_connection(
 account text PRIMARY KEY, generation bigint NOT NULL, status text NOT NULL, token bytea, changed timestamptz NOT NULL DEFAULT now());`

// Valid restricts authorization and token traffic to configured TLS endpoints.
func (p OAuthProfile) Valid() bool {
	if !valid(p.Account) || p.ClientID == "" || p.Secret == "" {
		return false
	}
	for _, raw := range []string{p.Authorize, p.Token, p.Revoke} {
		u, e := url.Parse(raw)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return false
		}
	}
	return true
}
func (a *App) provider() oauth2.Config {
	p := a.OAuth
	return oauth2.Config{ClientID: p.ClientID, ClientSecret: p.Secret, Scopes: p.Scopes, Endpoint: oauth2.Endpoint{AuthURL: p.Authorize, TokenURL: p.Token, AuthStyle: oauth2.AuthStyleInParams}, RedirectURL: a.Origin + "/admin/v1/connections/callback"}
}
func (a *App) providerContext(ctx context.Context) context.Context {
	c := http.Client{Timeout: 5 * time.Second, Transport: a.providerTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return context.WithValue(ctx, oauth2.HTTPClient, &c)
}
func (a *App) connectionAD() string {
	return digest([]string{a.OAuth.Account, a.OAuth.ClientID, a.OAuth.Token, a.Backend.Fingerprint()})
}
func (a *App) publishToken(ctx context.Context, t *oauth2.Token, gen int64, from string) error {
	if t == nil || !t.Valid() || !strings.EqualFold(t.Type(), "Bearer") {
		return denied
	}
	blob, e := a.seal(a.connectionAD(), t)
	if e != nil {
		return unavailable
	}
	tag, e := a.DB.Exec(ctx, "UPDATE eac_connection SET token=$1,status='ACTIVE',changed=now() WHERE account=$2 AND generation=$3 AND status=$4", blob, a.OAuth.Account, gen, from)
	if e != nil {
		return unavailable
	}
	if tag.RowsAffected() != 1 {
		return denied
	}
	return nil
}
func (a *App) businessToken(ctx context.Context) (string, error) {
	var gen int64
	var blob []byte
	var t oauth2.Token
	name := a.OAuth.Account
	if a.DB.QueryRow(ctx, "SELECT generation,token FROM eac_connection WHERE account=$1 AND status='ACTIVE'", name).Scan(&gen, &blob) != nil || a.open(a.connectionAD(), blob, &t) != nil {
		return "", denied
	}
	if t.Valid() {
		return t.AccessToken, nil
	}
	if t.RefreshToken == "" {
		return "", denied
	}
	tag, e := a.DB.Exec(ctx, "UPDATE eac_connection SET generation=generation+1,status='REFRESHING',changed=now() WHERE account=$1 AND generation=$2 AND status='ACTIVE'", name, gen)
	if e != nil || tag.RowsAffected() != 1 {
		return "", unavailable
	}
	cfg := a.provider()
	fresh, e := cfg.TokenSource(a.providerContext(ctx), &t).Token()
	if e != nil || a.publishToken(ctx, fresh, gen+1, "REFRESHING") != nil {
		a.DB.Exec(ctx, "UPDATE eac_connection SET status='REAUTHORIZE' WHERE account=$1 AND generation=$2 AND status='REFRESHING'", name, gen+1)
		return "", denied
	}
	if a.event(ctx, "broker", "refresh", name, M{"generation": gen + 1}) != nil {
		return "", unavailable
	}
	return fresh.AccessToken, nil
}
func (a *App) disconnect(ctx context.Context) string {
	var blob []byte
	var t oauth2.Token
	var gen int64
	if a.DB.QueryRow(ctx, `UPDATE eac_connection SET generation=generation+1,status='REVOCATION_PENDING',changed=now() WHERE account=$1 RETURNING token,generation`, a.OAuth.Account).Scan(&blob, &gen) != nil {
		return "UNAVAILABLE"
	}
	if a.open(a.connectionAD(), blob, &t) != nil {
		return "REVOCATION_PENDING"
	}
	c := a.providerContext(ctx).Value(oauth2.HTTPClient).(*http.Client)
	for _, v := range []string{t.AccessToken, t.RefreshToken} {
		if v == "" {
			continue
		}
		resp, e := c.PostForm(a.OAuth.Revoke, url.Values{"token": {v}, "client_id": {a.OAuth.ClientID}, "client_secret": {a.OAuth.Secret}})
		if e != nil {
			return "REVOCATION_PENDING"
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return "REVOCATION_PENDING"
		}
	}
	tag, e := a.DB.Exec(ctx, "UPDATE eac_connection SET token=NULL,status='REVOKED' WHERE account=$1 AND generation=$2", a.OAuth.Account, gen)
	if e != nil || tag.RowsAffected() != 1 {
		return "REVOCATION_PENDING"
	}
	return "REVOKED"
}

type flow struct {
	Actor, Verifier string
	Generation      int64
}

func (a *App) connection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, e := a.actor(r)
	if e != nil || u.Role != "operator" || a.scope(u) != "" || !a.OAuth.Valid() {
		fail(w, denied)
		return
	}
	name := a.OAuth.Account
	cfg := a.provider()
	if a.event(ctx, u.ID, r.Pattern, name, M{}) != nil {
		fail(w, unavailable)
		return
	}
	switch r.URL.Path {
	case "/admin/v1/connections/revoke":
		status := a.disconnect(ctx)
		if status == "UNAVAILABLE" {
			fail(w, unavailable)
			return
		}
		write(w, 200, M{"status": status})
	case "/admin/v1/connections/authorize":
		state := iam.ID()
		f := flow{Actor: u.ID, Verifier: oauth2.GenerateVerifier()}
		if a.DB.QueryRow(ctx, `INSERT INTO eac_connection(account,generation,status) VALUES($1,1,'AUTHORIZING')
 ON CONFLICT(account) DO UPDATE SET generation=eac_connection.generation+1,status='AUTHORIZING',changed=now() WHERE eac_connection.status IN ('REVOKED','AUTHORIZING','REAUTHORIZE') RETURNING generation`, name).Scan(&f.Generation) != nil {
			fail(w, conflict)
			return
		}
		raw, _ := json.Marshal(f)
		if a.Cache.Set(ctx, "business:"+state, raw, 5*time.Minute).Err() != nil {
			fail(w, unavailable)
			return
		}
		a.cookie(w, "business", state, 300)
		write(w, 200, M{"url": cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(f.Verifier), oauth2.AccessTypeOffline)})
	case "/admin/v1/connections/callback":
		c, e := r.Cookie("business")
		if e != nil || c.Value != r.URL.Query().Get("state") {
			fail(w, denied)
			return
		}
		var f flow
		raw, e := a.Cache.GetDel(ctx, "business:"+c.Value).Bytes()
		if e != nil || json.Unmarshal(raw, &f) != nil || f.Actor != u.ID {
			fail(w, denied)
			return
		}
		t, e := cfg.Exchange(a.providerContext(ctx), r.URL.Query().Get("code"), oauth2.VerifierOption(f.Verifier))
		if e != nil || a.publishToken(ctx, t, f.Generation, "AUTHORIZING") != nil {
			fail(w, denied)
			return
		}
		http.Redirect(w, r, "/", 303)
	default:
		var status string
		if a.DB.QueryRow(ctx, "SELECT coalesce((SELECT status FROM eac_connection WHERE account=$1),'UNLINKED')", name).Scan(&status) != nil {
			fail(w, unavailable)
			return
		}
		write(w, 200, M{"account": name, "status": status})
	}
}
