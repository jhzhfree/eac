//go:build integration

// Package integration checks a disposable local Casdoor profile only.
package integration

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/infra/oidc/casdoor"
)

const (
	origin    = "http://127.0.0.1:19000"
	address   = "http://casdoor:8000"
	tokenPath = "/api/login/oauth/access_token"
	resource  = "https://eac.example/runtime"
)

var client = &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func request(t *testing.T, path string, form url.Values, out any) int {
	t.Helper()
	var resp *http.Response
	var err error
	if form == nil {
		resp, err = client.Get(address + path)
	} else {
		resp, err = client.PostForm(address+path, form)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out) != nil {
		t.Fatalf("invalid JSON at %s (%d)", path, resp.StatusCode)
	}
	return resp.StatusCode
}

func decode(t *testing.T, part string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		t.Fatal("invalid encoding")
	}
	return b
}

func TestCasdoor(t *testing.T) {
	var doc struct {
		Issuer string
		Keys   string `json:"jwks_uri"`
		Token  string `json:"token_endpoint"`
	}
	if request(t, "/.well-known/openid-configuration", nil, &doc) != 200 || doc.Issuer != origin || doc.Keys != origin+"/.well-known/jwks" || doc.Token != origin+tokenPath {
		t.Fatal("unexpected discovery")
	}
	var jwks struct {
		Keys []struct{ Kid, Kty, N, E string }
	}
	if request(t, "/.well-known/jwks", nil, &jwks) != 200 {
		t.Fatal("missing JWKS")
	}
	secret := os.Getenv("PROBE_SECRET")
	if secret == "" {
		t.Fatal("missing secret")
	}
	for _, tc := range []struct{ name, password, aud string }{
		{"valid", secret, resource}, {"wrong-audience", secret, "https://other.example/runtime"}, {"wrong-secret", "invalid", resource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result struct {
				Token string `json:"access_token"`
				Error string
			}
			status := request(t, tokenPath, url.Values{"grant_type": {"client_credentials"}, "client_id": {"eac-probe"}, "client_secret": {tc.password}, "resource": {tc.aud}}, &result)
			if tc.name == "wrong-secret" {
				if result.Token != "" || result.Error == "" || status >= 500 {
					t.Fatal("expected OAuth rejection")
				}
				return
			}
			parts := strings.Split(result.Token, ".")
			if status != 200 || len(parts) != 3 {
				t.Fatal("expected signed JWT")
			}
			var h struct{ Alg, Kid string }
			if json.Unmarshal(decode(t, parts[0]), &h) != nil || h.Alg != "RS256" || h.Kid != "cert-built-in" {
				t.Fatal("unexpected JWT header")
			}
			hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			matches := 0
			for _, k := range jwks.Keys {
				if k.Kid != h.Kid || k.Kty != "RSA" {
					continue
				}
				matches++
				key := rsa.PublicKey{N: new(big.Int).SetBytes(decode(t, k.N)), E: int(new(big.Int).SetBytes(decode(t, k.E)).Int64())}
				if key.N.BitLen() < 2048 || key.E != 65537 || rsa.VerifyPKCS1v15(&key, crypto.SHA256, hash[:], decode(t, parts[2])) != nil {
					t.Fatal("invalid signature")
				}
			}
			if matches != 1 {
				t.Fatal("ambiguous or missing key")
			}
			var c casdoor.Claims
			binding := casdoor.Binding{Issuer: origin, Subject: "admin/eac-probe", ClientID: "eac-probe", Audience: resource}
			if json.Unmarshal(decode(t, parts[1]), &c) != nil {
				t.Fatal("invalid claims")
			}
			if len(c.Aud) != 1 || c.Aud[0] != tc.aud {
				t.Fatal("resource mapping changed")
			}
			if accepted := binding.Matches(c, time.Now()); accepted != (tc.name == "valid") {
				t.Fatal("audience mismatch")
			}
		})
	}
}
