package pilot

import (
	"context"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/infra/oidc/casdoor"
	"golang.org/x/oauth2"
	"net/http"
	"strings"
	"time"
)

type auth struct {
	web            oauth2.Config
	login, machine *oidc.IDTokenVerifier
}

func (a *App) initAuth() {
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{}}), a.IDP+"/.well-known/jwks")
	makeVerifier := func(client string) *oidc.IDTokenVerifier {
		return oidc.NewVerifier(a.Issuer, keys, &oidc.Config{ClientID: client, SupportedSigningAlgs: []string{"RS256"}})
	}
	a.auth = auth{web: oauth2.Config{ClientID: "pilot-web", ClientSecret: a.WebSecret, Endpoint: oauth2.Endpoint{AuthURL: a.Issuer + "/login/oauth/authorize", TokenURL: a.IDP + "/api/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams}, Scopes: []string{"openid", "profile"}, RedirectURL: a.Origin + "/auth/callback"}, login: makeVerifier("pilot-web"), machine: makeVerifier(a.Audience)}
}
func bearer(r *http.Request) string {
	v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return v
}
func (a *App) identify(r *http.Request, s State) (Identity, error) {
	token := bearer(r)
	proofToken, proof := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
	if proof {
		token = proofToken
	} else if r.Header.Get("DPoP") != "" {
		return Identity{}, unauthorized
	}
	now := time.Now()
	ctx := r.Context()
	if token == "" {
		return Identity{}, unauthorized
	}
	var claims struct {
		casdoor.Claims
		Cnf   *struct{ Jkt string }
		Scope string
	}
	opaque := strings.HasPrefix(token, "eac_")
	if !opaque {
		t, e := a.verifier(ctx, a.Audience, a.auth.machine).Verify(ctx, token)
		if e != nil || t.Claims(&claims) != nil || a.Scope != "" && !strings.Contains(" "+claims.Scope+" ", " "+a.Scope+" ") {
			return Identity{}, unauthorized
		}
	}
	for id, d := range s.Devices {
		if d.OctopEmployeeID != 0 || !d.ready() || s.Blocked["device/"+id] {
			continue
		}
		exp := d.Credential.Expiry
		if opaque {
			if !d.Credential.Accepts(token, now) {
				continue
			}
		} else {
			b := casdoor.Binding{Issuer: a.Issuer, Audience: a.Audience, Subject: d.Subject, ClientID: d.Client}
			if !b.Matches(claims.Claims, now) {
				continue
			}
			exp = claims.Exp
		}
		if !opaque && ((proof && (claims.Cnf == nil || claims.Cnf.Jkt == "" || claims.Cnf.Jkt != iam.Thumbprint(d.Credential.PublicKey))) || (!proof && claims.Cnf != nil)) {
			return Identity{}, unauthorized
		}
		if proof != d.RequireProof {
			return Identity{}, unauthorized
		}
		if proof {
			replay := iam.ProofID(r.Header.Get("DPoP"), token, r.Method, a.Origin+r.URL.EscapedPath(), d.Credential.PublicKey, now)
			if replay == "" {
				return Identity{}, unauthorized
			}
			ok, e := a.Cache.SetNX(ctx, "proof:"+replay, "1", 120*time.Second).Result()
			if e != nil {
				return Identity{}, unavailable
			}
			if !ok {
				return Identity{}, unauthorized
			}
		}
		return Identity{ID: id, Delegate: r.Header.Get("X-Delegation"), Stamp: digest(d), Until: exp}, nil
	}
	return Identity{}, unauthorized
}
func (a *App) actor(r *http.Request) (Actor, error) {
	if u, ok := a.Operators[bearer(r)]; ok && bearer(r) != "" {
		return u, nil
	}
	c, e := r.Cookie("session")
	if e != nil {
		return Actor{}, unauthorized
	}
	sub, e := a.Cache.Get(r.Context(), "session:"+iam.Hash(a.Issuer+a.Epoch)+":"+iam.Hash(c.Value)).Result()
	role, scope, scoped := strings.Cut(a.role(sub), "@")
	if scoped && (!valid(scope) || role == "auditor") {
		return Actor{}, unauthorized
	}
	if e != nil || !map[string]bool{"author": true, "operator": true, "user": true, "reviewer": true, "auditor": true}[role] {
		return Actor{}, unauthorized
	}
	return Actor{sub, role}, nil
}
func (a *App) cookie(w http.ResponseWriter, name, value string, lifetime int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, HttpOnly: true, Secure: strings.HasPrefix(a.Origin, "https://"), Path: "/", SameSite: http.SameSiteLaxMode, MaxAge: lifetime})
}
func (a *App) login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.URL.Path == "/auth/logout" {
		if c, e := r.Cookie("session"); e == nil {
			a.Cache.Del(ctx, "session:"+iam.Hash(a.Issuer+a.Epoch)+":"+iam.Hash(c.Value))
		}
		a.cookie(w, "session", "", -1)
		w.WriteHeader(204)
		return
	}
	if r.URL.Path == "/auth/login" {
		state := iam.ID()
		v := oauth2.GenerateVerifier()
		nonce := iam.ID()
		if a.Cache.Set(ctx, "oidc:"+iam.Hash(a.Issuer+a.Epoch)+":"+state, v+" "+nonce, 5*time.Minute).Err() != nil {
			fail(w, unavailable)
			return
		}
		a.cookie(w, "flow", state, 300)
		http.Redirect(w, r, a.auth.web.AuthCodeURL(state, oauth2.S256ChallengeOption(v), oidc.Nonce(nonce)), 302)
		return
	}
	flow, e := r.Cookie("flow")
	if e != nil || flow.Value != r.URL.Query().Get("state") {
		fail(w, denied)
		return
	}
	raw, e := a.Cache.GetDel(ctx, "oidc:"+iam.Hash(a.Issuer+a.Epoch)+":"+flow.Value).Result()
	v, nonce, ok := strings.Cut(raw, " ")
	if e != nil || !ok {
		fail(w, denied)
		return
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: &http.Transport{}, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	token, e := a.auth.web.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(v))
	if e != nil {
		fail(w, unauthorized)
		return
	}
	jwt, _ := token.Extra("id_token").(string)
	t, e := a.verifier(ctx, "pilot-web", a.auth.login).Verify(ctx, jwt)
	if e != nil || t.Nonce != nonce || a.role(t.Subject) == "" {
		fail(w, denied)
		return
	}
	ttl := min(time.Until(t.Expiry), time.Hour)
	sid := iam.ID()
	if ttl <= 0 || a.Cache.Set(ctx, "session:"+iam.Hash(a.Issuer+a.Epoch)+":"+iam.Hash(sid), t.Subject, ttl).Err() != nil {
		fail(w, unavailable)
		return
	}
	a.cookie(w, "session", sid, int(ttl.Seconds()))
	http.Redirect(w, r, "/", 303)
}

func (a *App) role(sub string) string {
	if sub == "" {
		return ""
	}
	if role, ok := a.Users[a.Issuer+"#"+sub]; ok {
		return role
	}
	if a.Issuer == "http://127.0.0.1:19000" && a.Backend.Environment == "test" {
		return a.Users[sub]
	}
	return ""
}
