package iam

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// ProofID validates the EAC Ed25519 DPoP profile. The caller must atomically
// reserve the returned replay key before granting access.
func ProofID(proof, token, method, uri, pinned string, now time.Time) string {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 || len(proof) > 4096 {
		return ""
	}
	dec := base64.RawURLEncoding.Strict()
	header, e1 := dec.DecodeString(parts[0])
	payload, e2 := dec.DecodeString(parts[1])
	sig, e3 := dec.DecodeString(parts[2])
	key, e4 := hex.DecodeString(pinned)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), sig) {
		return ""
	}
	var h struct {
		Alg, Typ string
		Jwk      struct{ Kty, Crv, X string }
	}
	var c struct {
		Jti, Htm, Htu, Ath string
		Iat                int64
	}
	if json.Unmarshal(header, &h) != nil || json.Unmarshal(payload, &c) != nil {
		return ""
	}
	if h.Alg != "EdDSA" || h.Typ != "dpop+jwt" || h.Jwk.Kty != "OKP" || h.Jwk.Crv != "Ed25519" || h.Jwk.X != dec.EncodeToString(key) {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	if c.Htm != method || c.Htu != uri || c.Ath != dec.EncodeToString(sum[:]) || c.Iat < now.Unix()-60 || c.Iat > now.Unix()+5 || len(c.Jti) < 16 || len(c.Jti) > 128 {
		return ""
	}
	return Hash(pinned + ":" + c.Jti)
}

// Thumbprint returns the RFC 7638 SHA-256 thumbprint of the enrollment key.
func Thumbprint(pin string) string {
	key, err := hex.DecodeString(pin)
	if err != nil || len(key) != 32 {
		return ""
	}
	enc := base64.RawURLEncoding
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + enc.EncodeToString(key) + `"}`))
	return enc.EncodeToString(sum[:])
}
