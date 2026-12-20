package pilot

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/jhzhfree/eac/internal/iam"
)

const (
	octopJiraPath = "/mcp/jira"
	octopOAPath   = "/mcp/oa"
)

var (
	octopClient        = regexp.MustCompile(`^octop-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	workloadGeneration = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type workloadAuth struct {
	issuer, audience, policySecret, path string
	proofRequired                        bool
	clientID                             *regexp.Regexp
	client                               *http.Client
	verifier                             *oidc.IDTokenVerifier
}

// RegisterOctopJira trusts a single Octop issuer for the read-only Jira MCP endpoint.
func (a *App) RegisterOctopJira(issuer, secret string) error {
	auth, err := a.newWorkloadAuth(issuer, secret, octopJiraPath, octopClient, false)
	if err == nil {
		a.octopJira = auth
	}
	return err
}

// RegisterOctopOA confines employee write requests to a proof-bound OA audience.
func (a *App) RegisterOctopOA(issuer, secret string) error {
	auth, err := a.newWorkloadAuth(issuer, secret, octopOAPath, octopClient, true)
	if err == nil {
		a.octopOA = auth
	}
	return err
}

func (a *App) octopAuth(service string) *workloadAuth {
	switch service {
	case "jira":
		return a.octopJira
	case "oa":
		return a.octopOA
	default:
		return nil
	}
}

func (a *App) newWorkloadAuth(issuer, secret, path string, clientID *regexp.Regexp, proofRequired bool) (*workloadAuth, error) {
	issuerURL, err := url.Parse(issuer)
	if err != nil || !httpsEndpoint(issuerURL) || !strings.HasSuffix(issuerURL.Path, "/identity") {
		return nil, invalid
	}
	origin, err := url.Parse(a.Origin)
	if err != nil || !httpsEndpoint(origin) || origin.Path != "" {
		return nil, invalid
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(secret)
	if err != nil || len(key) < 32 || len(secret) > 128 {
		return nil, invalid
	}
	client := &http.Client{
		Transport:     &http.Transport{},
		Timeout:       4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	audience := a.Origin + path
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), issuer+"/.well-known/jwks.json")
	return &workloadAuth{
		issuer: issuer, audience: audience, policySecret: secret, client: client,
		path: path, clientID: clientID, proofRequired: proofRequired,
		verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{"RS256"}}),
	}, nil
}

func httpsEndpoint(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == "" &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.RawPath == ""
}

func (o *workloadAuth) verify(r *http.Request, maxLifetime time.Duration, proofRequired bool) (*oidc.IDToken, string, error) {
	token := bearer(r)
	proof := r.Header.Values("DPoP")
	if proofRequired {
		var ok bool
		token, ok = strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
		if !ok || len(proof) != 1 {
			return nil, "", unauthorized
		}
	} else if len(proof) != 0 {
		return nil, "", unauthorized
	}
	if token == "" || len(token) > 8192 || len(r.Header.Values("Authorization")) != 1 ||
		r.Header.Get("X-Delegation") != "" {
		return nil, "", unauthorized
	}
	verified, err := o.verifier.Verify(r.Context(), token)
	if err != nil || len(verified.Audience) != 1 || verified.Audience[0] != o.audience ||
		!o.clientID.MatchString(verified.Subject) || verified.Expiry.After(time.Now().Add(maxLifetime)) {
		return nil, "", unauthorized
	}
	return verified, token, nil
}

func (o *workloadAuth) identifyOctop(a *App, r *http.Request, s State, service string) (Identity, error) {
	verified, token, err := o.verify(r, 5*time.Minute, o.proofRequired)
	if err != nil {
		return Identity{}, err
	}
	ctx := r.Context()
	var claims struct {
		ClientID      string                `json:"client_id"`
		AgentID       string                `json:"agent_id"`
		EmployeeID    int64                 `json:"employee_id"`
		SubjectType   string                `json:"subject_type"`
		Scope         string                `json:"scope"`
		CredentialRef string                `json:"credential_ref"`
		Generation    string                `json:"workload_generation"`
		Confirmation  *struct{ Jkt string } `json:"cnf"`
	}
	if verified.Claims(&claims) != nil ||
		claims.ClientID != verified.Subject || claims.CredentialRef != verified.Subject ||
		claims.SubjectType != "workload" || claims.Scope != "mcp:access" ||
		claims.EmployeeID < 1 || !valid(claims.AgentID) || !workloadGeneration.MatchString(claims.Generation) ||
		(claims.Confirmation != nil) != o.proofRequired {
		return Identity{}, unauthorized
	}
	for id, d := range s.Devices {
		if d.OctopEmployeeID != claims.EmployeeID || d.octopService() != service || d.RequireProof != o.proofRequired || d.Agent != claims.AgentID ||
			d.Client != verified.Subject || d.Subject != verified.Subject || s.Blocked["device/"+id] {
			continue
		}
		if o.proofRequired {
			if err := o.consumeProof(a, r, token, claims.Confirmation.Jkt, "octop-proof:"); err != nil {
				return Identity{}, err
			}
		}
		if err := o.active(ctx, d.Client, claims.Generation); err != nil {
			return Identity{}, err
		}
		return Identity{ID: id, Stamp: digest(d), Until: verified.Expiry.Unix(), OctopGeneration: claims.Generation}, nil
	}
	return Identity{}, unauthorized
}

func (o *workloadAuth) consumeProof(a *App, r *http.Request, access, thumbprint, namespace string) error {
	replay := workloadProofID(r.Header.Get("DPoP"), access, r.Method, o.audience, thumbprint, time.Now())
	if replay == "" {
		return unauthorized
	}
	fresh, err := a.Cache.SetNX(r.Context(), namespace+replay, "1", 120*time.Second).Result()
	if err != nil {
		return unavailable
	}
	if !fresh {
		return unauthorized
	}
	return nil
}

func workloadProofID(proof, access, method, audience, thumbprint string, now time.Time) string {
	if len(proof) > 4096 || len(thumbprint) != 43 {
		return ""
	}
	message, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(message.Signatures) != 1 {
		return ""
	}
	header := message.Signatures[0].Protected
	key := header.JSONWebKey
	if header.ExtraHeaders["typ"] != "dpop+jwt" || key == nil || !key.IsPublic() {
		return ""
	}
	public, ok := key.Key.(*rsa.PublicKey)
	if !ok || public.N.BitLen() < 2048 || public.N.BitLen() > 4096 {
		return ""
	}
	fingerprint, err := key.Thumbprint(crypto.SHA256)
	if err != nil || base64.RawURLEncoding.EncodeToString(fingerprint) != thumbprint {
		return ""
	}
	payload, err := message.Verify(public)
	var c struct {
		Jti, Htm, Htu, Ath string
		Iat                int64
	}
	sum := sha256.Sum256([]byte(access))
	if err != nil || decode(bytes.NewReader(payload), &c) != nil || !valid(c.Jti) || len(c.Jti) < 16 ||
		c.Htm != method || c.Htu != audience || c.Ath != base64.RawURLEncoding.EncodeToString(sum[:]) ||
		c.Iat < now.Unix()-60 || c.Iat > now.Unix()+5 {
		return ""
	}
	return iam.Hash(thumbprint + ":" + c.Jti)
}

func (o *workloadAuth) active(ctx context.Context, client, generation string) error {
	return o.checkPolicy(ctx, client, generation, nil)
}

func (o *workloadAuth) checkPolicy(ctx context.Context, client, generation string, scope url.Values) error {
	if !o.clientID.MatchString(client) || !workloadGeneration.MatchString(generation) {
		return unauthorized
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.issuer+"/v1/workloads/"+client+"/policy", nil)
	if err != nil {
		return unavailable
	}
	req.URL.RawQuery = scope.Encode()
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

func (a *App) octopOAActive(ctx context.Context, p Identity, d Device) error {
	if d.OctopEmployeeID == 0 || d.octopService() != "oa" {
		return nil
	}
	if a.octopOA == nil || !d.RequireProof || p.Stamp != digest(d) {
		return denied
	}
	return a.octopOA.active(ctx, d.Client, p.OctopGeneration)
}
