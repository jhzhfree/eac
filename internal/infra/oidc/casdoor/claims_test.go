package casdoor

import (
	"testing"
	"time"
)

func TestMachineBinding(t *testing.T) {
	b := Binding{"issuer", "client", "admin/probe", "runtime"}
	valid := Claims{"issuer", "admin/probe", "client", "application", "access-token", []string{"runtime"}, 110, 90, 90}
	now := time.Unix(100, 0)
	if !b.Matches(valid, now) {
		t.Fatal("expected matching machine")
	}
	for name, mutate := range map[string]func(*Claims){
		"issuer":           func(c *Claims) { c.Iss = "other" },
		"client":           func(c *Claims) { c.Azp = "other" },
		"subject":          func(c *Claims) { c.Sub = "other" },
		"human":            func(c *Claims) { c.Type = "user" },
		"id token":         func(c *Claims) { c.TokenType = "id-token" },
		"expired":          func(c *Claims) { c.Exp = 100 },
		"future":           func(c *Claims) { c.Nbf = 109 },
		"extra audience":   func(c *Claims) { c.Aud = []string{"runtime", "other"} },
		"missing audience": func(c *Claims) { c.Aud = nil },
	} {
		c := valid
		mutate(&c)
		if b.Matches(c, now) {
			t.Errorf("accepted %s", name)
		}
	}
}
