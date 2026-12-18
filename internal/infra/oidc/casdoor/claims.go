// Package casdoor describes the pinned machine access token profile.
package casdoor

import "time"

// Binding must come from trusted configuration, never from the presented token.
type Binding struct {
	Issuer, ClientID, Subject, Audience string
}

// Claims contains only fields used by this profile.
type Claims struct {
	Iss, Sub, Azp, Type, TokenType string
	Aud                            []string
	Exp, Nbf, Iat                  int64
}

// Matches checks claims after signature verification. The caller still needs
// live instance state, tenant isolation and an explicit grant before execution.
func (b Binding) Matches(c Claims, now time.Time) bool {
	t := now.Unix()
	return b.Issuer != "" && b.ClientID != "" && b.Subject != "" && b.Audience != "" &&
		c.Iss == b.Issuer && c.Sub == b.Subject && c.Azp == b.ClientID &&
		c.Type == "application" && c.TokenType == "access-token" &&
		len(c.Aud) == 1 && c.Aud[0] == b.Audience &&
		c.Exp > t && c.Iat > 0 && c.Iat <= t+5 && c.Iat < c.Exp && c.Nbf <= t+5 && c.Nbf < c.Exp
}
