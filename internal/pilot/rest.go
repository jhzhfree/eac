package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/gitlab"
)

// Only deployment configuration can bind a system to a host and credential.
// Routes map exact "METHOD /template" entries to a receipt prefix for writes.
type businessAccount struct {
	Project, SecretRef, Auth string
	Write, Disabled          bool
}
type restProfile struct {
	release                                                               func()
	binding                                                               *AccountBinding
	Zone                                                                  string                     `json:"zone,omitempty"`
	Accounts                                                              map[string]businessAccount `json:"accounts,omitempty"`
	Approval                                                              []string                   `json:"approval,omitempty"`
	ReadOnly                                                              bool                       `json:"readOnly,omitempty"`
	Disabled                                                              bool                       `json:"disabled,omitempty"`
	members                                                               map[string]*restProfile
	Scope                                                                 contract.ScopeFields
	Idempotent                                                            bool
	Endpoint, Network, Account, Project, Auth, SecretRef, Version, Health string
	Routes                                                                map[string]string
	backend                                                               *Backend
	secret                                                                string
}

var fixedPath = regexp.MustCompile("^(/[a-zA-Z0-9_-]+)+$")

// RegisterREST installs independent credentials and connection pools before serving.
func (a *App) RegisterREST(config, secrets string) error {
	var profiles map[string]*restProfile
	if secrets == "" {
		secrets = "{}"
	}
	var vault map[string]string
	if !contract.Unique([]byte(config), false) || decode(strings.NewReader(config), &profiles) != nil || decode(strings.NewReader(secrets), &vault) != nil || len(profiles) == 0 {
		return invalid
	}
	used := map[string]bool{}
	for sys, p := range profiles {
		if p == nil || !valid(sys, p.Account, p.Project, p.SecretRef, p.Version) || p.Auth != "bearer" && p.Auth != "apiKey" || !strings.HasPrefix(p.Endpoint, "https://") || strings.ContainsAny(p.Endpoint, "?#") || !fixedPath.MatchString(p.Health) || len(p.Routes) == 0 || used[p.Account] || used[p.SecretRef] {
			return invalid
		}
		if p.Scope == (contract.ScopeFields{}) {
			p.Scope = contract.ScopeFields{Subject: "subject", Project: "project", RequestID: "requestId", ReceiptID: "receiptId"}
		}
		if !p.Scope.Valid() {
			return invalid
		}
		if _, ok := a.Accounts[p.Account]; ok {
			return invalid
		}
		used[p.Account] = true
		used[p.SecretRef] = true
		target := p.Zone
		if target == "" {
			target = a.Backend.Zone
		}
		if !valid(target) {
			return invalid
		}
		local := target == a.Backend.Zone
		if local {
			p.secret = vault[p.SecretRef]
		}
		if local && !p.Disabled && !validSecret(p.secret) {
			return invalid
		}
		p.backend = &Backend{Endpoint: p.Endpoint, Network: p.Network, Environment: a.Backend.Environment, Zone: target, Writes: a.Backend.Writes}
		if p.backend.Init() != nil {
			return invalid
		}
		if len(p.Accounts) > 31 {
			return invalid
		}
		p.members = map[string]*restProfile{p.Account: p}
		for name, acct := range p.Accounts {
			if _, exists := a.Accounts[name]; exists || !valid(name, acct.Project, acct.SecretRef) || used[name] || used[acct.SecretRef] {
				return invalid
			}
			used[name] = true
			used[acct.SecretRef] = true
			child := *p
			child.Account, child.Project, child.SecretRef = name, acct.Project, acct.SecretRef
			child.ReadOnly, child.Disabled = !acct.Write, acct.Disabled
			if acct.Auth != "" {
				child.Auth = acct.Auth
			}
			if local {
				child.secret = vault[acct.SecretRef]
			}
			if child.Auth != "bearer" && child.Auth != "apiKey" || local && !child.Disabled && !validSecret(child.secret) {
				return invalid
			}
			p.members[name] = &child
		}
		for _, route := range p.Approval {
			if p.Routes[route] == "" {
				return invalid
			}
		}
		for k, prefix := range p.Routes {
			method, path, ok := strings.Cut(k, " ")
			if !ok || !strings.HasPrefix(path, "/") || len(path) > 256 || method == "GET" && prefix != "" || method != "GET" && (!p.Idempotent || !fixedPath.MatchString(prefix) || len(prefix) > 200) {
				return invalid
			}
			switch method {
			case "GET", "POST", "PUT", "PATCH", "DELETE":
			default:
				return invalid
			}
		}
	}
	a.rest = profiles
	return nil
}
func validSecret(v string) bool { return len(v) >= 32 && !strings.ContainsAny(v, " \r\n\t") }
func (p *restProfile) member(name string) *restProfile {
	if p == nil {
		return nil
	}
	m := p.members[name]
	if m == nil || m.Disabled {
		return nil
	}
	return m
}
func (a *App) project(s State, r Release, account string) string {
	if r.MCP != nil {
		if f := a.sources[r.Source]; f != nil && f.Account == account {
			return f.Project
		}
		return ""
	}
	if r.Contract == nil {
		return a.Accounts[account].Project
	}
	if p := a.member(s, r.System, account); p != nil {
		return p.Project
	}
	return ""
}
func (p *restProfile) writes() bool {
	if p.Disabled || p.ReadOnly {
		return false
	}
	for _, prefix := range p.Routes {
		if prefix != "" && p.backend.Writes {
			return true
		}
	}
	return false
}
func (s *restProfile) fingerprint() string {
	return digest([]any{"rest-v1", s, s.backend.Fingerprint()})
}
func restOperation(spec *contract.Spec) string {
	if spec.Method == "GET" {
		return "list"
	}
	return "create"
}
func (p *restProfile) operation(s *contract.Spec) string {
	for _, route := range p.Approval {
		if route == s.Method+" "+s.Path {
			return "submit"
		}
	}
	return restOperation(s)
}
func (a *App) restRevision(m Manifest, x System) string {
	p := a.rest[m.System]
	if p == nil || m.Source != "" || m.Pin != "" || x.Zone != p.backend.Zone || x.Environment != p.backend.Environment || m.Operation != p.operation(m.Contract) || m.Contract.Validate() != nil {
		return ""
	}
	if _, ok := p.Routes[m.Contract.Method+" "+m.Contract.Path]; !ok || m.Operation != "list" && !p.backend.Writes {
		return ""
	}
	if x.Zone != a.Backend.Zone {
		b, ok := a.Hub.Route(x.Zone)
		if !ok || b.Environment != x.Environment {
			return ""
		}
		return digest([]any{m, x, p.fingerprint(), b})
	}
	return digest([]any{m, x, p.fingerprint()})
}
func (p *restProfile) request(ctx context.Context, method string, b contract.Request, who, id string, versionedSource bool) (*http.Response, error) {
	if p.secret == "" || p.Disabled {
		return nil, denied
	}
	var payload []byte
	if len(b.Body) > 0 {
		payload, _ = json.Marshal(b.Body)
	}
	req, e := http.NewRequestWithContext(ctx, method, p.Endpoint+b.Path, bytes.NewReader(payload))
	if e != nil {
		return nil, invalid
	}
	req.URL.RawQuery = b.Query.Encode()
	for k, v := range b.Headers {
		req.Header.Set(k, v)
	}
	if p.Auth == "apiKey" {
		req.Header.Set("X-API-Key", p.secret)
	} else {
		req.Header.Set("Authorization", "Bearer "+p.secret)
	}
	req.Header.Set("Accept", "application/json")
	if who != "" {
		req.Header.Set("X-EAC-Subject", who)
		req.Header.Set("X-EAC-Project", p.Project)
		req.Header.Set("X-EAC-Request-Id", id)
	}
	if method != "GET" {
		req.Header.Set("Idempotency-Key", id)
		// A lost write response must go to receipt lookup. A rewindable body and
		// an idempotency header otherwise let net/http replay a submitted write.
		req.GetBody = nil
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, e := p.backend.Execute(req)
	if e != nil {
		return nil, downstream
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		resp.Body.Close()
		return nil, business
	}
	if versionedSource && resp.StatusCode == http.StatusConflict {
		resp.Body.Close()
		return nil, staleSource
	}
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		resp.Body.Close()
		return nil, downstream
	}
	return resp, nil
}
func (p *restProfile) probe(ctx context.Context) error {
	resp, e := p.request(ctx, "GET", contract.Request{Path: p.Health}, "", "", false)
	if e != nil {
		return e
	}
	resp.Body.Close()
	return nil
}
func (a *App) executeREST(ctx context.Context, p *restProfile, r Release, account, who, id string, args M, lookup bool, authorize func(context.Context) bool) ([]M, int64, error) {
	p, err := a.resolve(ctx, p)
	if err != nil {
		return nil, 0, err
	}
	defer p.finish()
	s := r.Contract
	if p == nil || account != p.Account || !valid(who, id) || s == nil {
		return nil, 0, denied
	}
	method := s.Method
	prefix, ok := p.Routes[method+" "+s.Path]
	if !ok || method != "GET" && (!p.writes() || prefix == "") {
		return nil, 0, denied
	}
	var b contract.Request
	if lookup {
		if prefix == "" {
			return nil, 0, denied
		}
		method = "GET"
		b.Path = prefix + "/" + id
		if isGitLabTestPipelineStart(r) {
			branch, _ := args["branch"].(string)
			commit, _ := args["commit"].(string)
			if !gitlab.ValidTestBranch(branch) || !gitlab.ValidCommit(commit) {
				return nil, 0, invalid
			}
			b.Query = url.Values{"branch": {branch}, "commit": {commit}}
		}
		if isGitLabTestChange(r) {
			change, ok := gitLabChangeInput(args)
			if !ok {
				return nil, 0, invalid
			}
			b.Query = url.Values{"run_id": {change.RunID}, "base_sha": {change.Base}, "digest": {change.Digest()}}
		}
	} else {
		var err error
		b, err = s.Bind(args)
		if err != nil {
			return nil, 0, invalid
		}
	}
	if authorize != nil && !authorize(ctx) {
		return nil, 0, denied
	}
	resp, e := p.request(ctx, method, b, who, id, !lookup && isGitLabTestChange(r))
	if e != nil {
		return nil, 0, e
	}
	defer resp.Body.Close()
	typ, _, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if e != nil || typ != "application/json" {
		return nil, 0, downstream
	}
	const limit = 1 << 20
	data, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var raw any
	if e != nil || len(data) > limit || !contract.Unique(data, false) || json.Unmarshal(data, &raw) != nil {
		return nil, 0, downstream
	}
	if row, ok := raw.(map[string]any); lookup && isOAProcessing(r) && ok && row["outcome"] == "NOT_APPLIED" {
		order, _ := args["work_order_id"].(string)
		if _, hasReceipt := row[p.Scope.ReceiptID]; hasReceipt || !oaOrder.MatchString(order) ||
			row["orderId"] != order || row[p.Scope.Subject] != who || row[p.Scope.Project] != p.Project ||
			row[p.Scope.RequestID] != id {
			return nil, 0, downstream
		}
		return nil, 0, oaReceiptNotApplied
	}
	rows, receipt, e := s.Project(raw, who, p.Project, id, p.Scope)
	if e != nil {
		return nil, 0, downstream
	}
	return rows, receipt, nil
}
func (a *App) lookupReceipt(ctx context.Context, s State, r Release, account, who, id string, args M, check func(context.Context) bool) (int64, error) {
	if r.MCP != nil {
		return 0, denied
	}
	if r.Contract != nil {
		_, n, e := a.routeREST(ctx, s, r, account, who, id, args, "receipt", check)
		return n, e
	}
	rows, e := a.routed(ctx, s, r, account, who, "receipt", id, Input{}, check)
	if e != nil {
		return 0, e
	}
	if len(rows) != 1 {
		return 0, downstream
	}
	return rows[0].ID, nil
}
func (r Release) accepts(in Input) bool {
	if r.MCP != nil {
		return (r.Operation == "list" && in.Key == "" || r.Operation == "submit" && valid(in.Key)) && r.MCP.MCPArguments(in.args)
	}
	if r.Contract == nil {
		return in.args == nil && in.check(r.Operation)
	}
	if r.Operation == "list" && in.Key != "" || r.Operation != "list" && !valid(in.Key) {
		return false
	}
	_, e := r.Contract.Bind(in.args)
	return e == nil
}
func (r Release) parseInput(data []byte) (Input, error) {
	var in Input
	if r.Contract == nil && r.MCP == nil {
		err := decode(bytes.NewReader(data), &in)
		return in, err
	}
	if !contract.Unique(data, false) || json.Unmarshal(data, &in.args) != nil || in.args == nil {
		return Input{}, invalid
	}
	if k, ok := in.args["key"]; ok {
		key, ok := k.(string)
		if !ok || !valid(key) {
			return Input{}, invalid
		}
		in.Key = key
		delete(in.args, "key")
	}
	return in, nil
}
