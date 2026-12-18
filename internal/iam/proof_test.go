package iam

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func TestProofBinding(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	pin := hex.EncodeToString(pub)
	enc := base64.RawURLEncoding.EncodeToString
	hash := sha256.Sum256([]byte("token"))
	msg := enc([]byte(fmt.Sprintf(`{"alg":"EdDSA","typ":"dpop+jwt","jwk":{"kty":"OKP","crv":"Ed25519","x":"%s"}}`, enc(pub)))) + "." + enc([]byte(fmt.Sprintf(`{"ath":"%s","htu":"https://eac/call","htm":"POST","iat":100,"jti":"0123456789abcdef"}`, enc(hash[:]))))
	jwt := msg + "." + enc(ed25519.Sign(priv, []byte(msg)))
	for _, tc := range []struct {
		tok, verb, url string
		at             int64
		ok             bool
	}{{"token", "POST", "https://eac/call", 100, true}, {"other", "POST", "https://eac/call", 100, false}, {"token", "GET", "https://eac/call", 100, false}, {"token", "POST", "https://eac/other", 100, false}, {"token", "POST", "https://eac/call", 161, false}} {
		if (ProofID(jwt, tc.tok, tc.verb, tc.url, pin, time.Unix(tc.at, 0)) != "") != tc.ok {
			t.Fatal(tc)
		}
	}
}
