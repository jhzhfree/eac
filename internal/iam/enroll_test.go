package iam

import (
	"crypto/ed25519"
	"encoding/hex"
	"testing"
	"time"
)

func TestLifecycle(t *testing.T) {
	now := time.Now()
	pub, priv, _ := ed25519.GenerateKey(nil)
	pk := hex.EncodeToString(pub)
	c, invite := Invite(now)
	nonce := c.Start(invite, pk, now)
	if nonce == "" || c.Start(invite, pk, now) != "" || c.Finish("invalid", now) != "" {
		t.Fatal("challenge")
	}
	proof := hex.EncodeToString(ed25519.Sign(priv, []byte(nonce)))
	key := c.Finish(proof, now)
	if key == "" || c.Finish(proof, now) != "" || !c.Accepts(key, now) || c.Accepts(key, now.Add(31*24*time.Hour)) {
		t.Fatal("proof/expiry")
	}
	c.Rotate(now)
	if c.Accepts(key, now) {
		t.Fatal("rotation")
	}
}
