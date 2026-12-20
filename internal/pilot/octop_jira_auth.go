package pilot

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

const octopJiraPath = "/mcp/jira"

var (
	octopClient     = regexp.MustCompile(`^octop-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	octopGeneration = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type octopJiraAuth struct {
	issuer, audience, policySecret string
	client                         *http.Client
	verifier                       *oidc.IDTokenVerifier
}

// RegisterOctopJira trusts a single Octop issuer for the read-only Jira MCP endpoint.
func (a *App) RegisterOctopJira(issuer, secret string) error {
	issuerURL, err := url.Parse(issuer)
	if err != nil || !httpsEndpoint(issuerURL) || !strings.HasSuffix(issuerURL.Path, "/identity") {
		return invalid
	}
	origin, err := url.Parse(a.Origin)
	if err != nil || !httpsEndpoint(origin) || origin.Path != "" {
		return invalid
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(secret)
	if err != nil || len(key) < 32 || len(secret) > 128 {
		return invalid
	}
	client := &http.Client{
		Transport:     &http.Transport{},
		Timeout:       4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	audience := a.Origin + octopJiraPath
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), issuer+"/.well-known/jwks.json")
	a.octopJira = &octopJiraAuth{
		issuer: issuer, audience: audience, policySecret: secret, client: client,
		verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{"RS256"}}),
	}
	return nil
}

func httpsEndpoint(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == "" &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.RawPath == ""
}

func (o *octopJiraAuth) identify(r *http.Request, s State) (Identity, error) {
	token := bearer(r)
	if token == "" || len(token) > 8192 || len(r.Header.Values("Authorization")) != 1 ||
		r.Header.Get("X-Delegation") != "" || r.Header.Get("DPoP") != "" {
		return Identity{}, unauthorized
	}
	ctx := r.Context()
	verified, err := o.verifier.Verify(ctx, token)
	if err != nil || len(verified.Audience) != 1 || verified.Audience[0] != o.audience ||
		verified.Expiry.After(time.Now().Add(5*time.Minute)) {
		return Identity{}, unauthorized
	}
	var claims struct {
		ClientID      string `json:"client_id"`
		AgentID       string `json:"agent_id"`
		EmployeeID    int64  `json:"employee_id"`
		SubjectType   string `json:"subject_type"`
		Scope         string `json:"scope"`
		CredentialRef string `json:"credential_ref"`
		Generation    string `json:"workload_generation"`
	}
	if verified.Claims(&claims) != nil || !octopClient.MatchString(verified.Subject) ||
		claims.ClientID != verified.Subject || claims.CredentialRef != verified.Subject ||
		claims.SubjectType != "workload" || claims.Scope != "mcp:access" ||
		claims.EmployeeID < 1 || !valid(claims.AgentID) || !octopGeneration.MatchString(claims.Generation) {
		return Identity{}, unauthorized
	}
	for id, d := range s.Devices {
		if d.OctopEmployeeID != claims.EmployeeID || d.Agent != claims.AgentID ||
			d.Client != verified.Subject || d.Subject != verified.Subject || s.Blocked["device/"+id] {
			continue
		}
		if err := o.active(ctx, d.Client, claims.Generation); err != nil {
			return Identity{}, err
		}
		return Identity{ID: id, Stamp: digest(d), Until: verified.Expiry.Unix()}, nil
	}
	return Identity{}, unauthorized
}

func (o *octopJiraAuth) active(ctx context.Context, client, generation string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.issuer+"/v1/workloads/"+client+"/policy", nil)
	if err != nil {
		return unavailable
	}
	req.Header.Set("Authorization", "Bearer "+o.policySecret)
	resp, err := o.client.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	var policy struct {
		Active     bool
		Generation string
	}
	if err != nil || resp.StatusCode != http.StatusOK || len(data) > 4096 || decode(bytes.NewReader(data), &policy) != nil {
		return unavailable
	}
	if !policy.Active || policy.Generation != generation {
		return unauthorized
	}
	return nil
}
