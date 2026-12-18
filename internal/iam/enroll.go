// Package iam owns one-use device enrollment and opaque API keys.
package iam

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

func ID() string           { var b [24]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func Hash(v string) string { b := sha256.Sum256([]byte(v)); return hex.EncodeToString(b[:]) }

type Credential struct {
	Invitation, Challenge, PublicKey, KeyHash string
	Deadline, Expiry                          int64
}

func Invite(now time.Time) (Credential, string) {
	v := ID()
	return Credential{Invitation: Hash(v), Deadline: now.Unix() + 600}, v
}
func (c *Credential) Start(v, public string, now time.Time) string {
	key, err := hex.DecodeString(public)
	if err != nil || len(key) != ed25519.PublicKeySize || now.Unix() >= c.Deadline || Hash(v) != c.Invitation {
		return ""
	}
	c.Invitation = ""
	c.PublicKey = public
	c.Challenge = ID()
	c.Deadline = now.Unix() + 120
	return c.Challenge
}
func (c *Credential) Finish(sig string, now time.Time) string {
	key, _ := hex.DecodeString(c.PublicKey)
	proof, _ := hex.DecodeString(sig)
	if c.Challenge == "" || now.Unix() >= c.Deadline || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(c.Challenge), proof) {
		return ""
	}
	c.Challenge = ""
	return c.Rotate(now)
}
func (c *Credential) Rotate(now time.Time) string {
	v := "eac_" + ID()
	c.KeyHash = Hash(v)
	c.Expiry = now.Add(30 * 24 * time.Hour).Unix()
	return v
}
func (c Credential) Accepts(key string, now time.Time) bool {
	return now.Unix() < c.Expiry && c.KeyHash == Hash(key)
}
