package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/ticket"
	"io"
	"net/http"
)

// Source allows one stateless MCP read tool per deployment-owned alias.
type Source struct {
	Origin, Network, Service, Tool, Account, Token, AuthorizationVersion string
	client                                                               *http.Client
}

// RegisterSources binds independent credentials to fixed HTTPS destinations.
func (a *App) RegisterSources(raw string) error {
	var sources map[string]*Source
	if json.Unmarshal([]byte(raw), &sources) != nil || len(sources) == 0 {
		return invalid
	}
	for alias, f := range sources {
		if f == nil || !valid(alias, f.Service, f.Tool, f.AuthorizationVersion) || len(f.Token) < 32 || a.Accounts[f.Account].Project == "" {
			return invalid
		}
		b := Backend{Endpoint: f.Origin, Network: f.Network, Environment: "production"}
		if b.Init() != nil {
			return invalid
		}
		f.client = b.client
	}
	a.sources = sources
	return nil
}

func (f *Source) rpc(ctx context.Context, method string, params M, result any) error {
	msg, _ := json.Marshal(M{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, e := http.NewRequestWithContext(ctx, "POST", f.Origin+"/mcp/"+f.Service, bytes.NewReader(msg))
	if e != nil {
		return invalid
	}
	req.Header.Set("Authorization", "Bearer "+f.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	resp, e := f.client.Do(req)
	if e != nil {
		return unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return denied
	}
	if resp.StatusCode != 200 {
		return downstream
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	var x struct {
		ID      int
		JSONRPC string
		Result  json.RawMessage
		Error   any
	}
	if e != nil || len(raw) > 65536 || json.Unmarshal(raw, &x) != nil || x.JSONRPC != "2.0" || x.ID != 1 || x.Error != nil || json.Unmarshal(x.Result, result) != nil {
		return downstream
	}
	return nil
}

func (f *Source) inspect(ctx context.Context) (M, error) {
	var list struct {
		Tools      []M
		NextCursor string
	}
	if e := f.rpc(ctx, "tools/list", M{}, &list); e != nil {
		return nil, e
	}
	if list.NextCursor != "" {
		return nil, denied
	}
	var tool M
	for _, v := range list.Tools {
		if v["name"] != f.Tool {
			continue
		}
		meta, _ := v["annotations"].(map[string]any)
		description, _ := v["description"].(string)
		if tool != nil || meta["readOnlyHint"] != true || description == "" || len(description) > 240 || digest(v["inputSchema"]) != digest(schema("list")) {
			return nil, denied
		}
		// A deployment counter advances on unrelated grants. Pin the tool revision itself.
		if metadata, ok := v["_meta"].(map[string]any); ok {
			delete(metadata, "eac/version")
		}
		tool = v
	}
	if tool == nil {
		return nil, denied
	}
	return M{"pin": digest([]any{f.binding(), tool}), "description": tool["description"], "tool": f.Tool, "origin": f.Origin, "service": f.Service, "account": f.Account, "authorizationVersion": f.AuthorizationVersion, "inputSchema": schema("list")}, nil
}
func (f *Source) binding() string {
	return digest([]string{f.Origin, f.Network, f.Service, f.Tool, f.Account, f.AuthorizationVersion, digest(f.Token)})
}

func (f *Source) read(ctx context.Context, who, project string, in Input) ([]ticket.Item, error) {
	var res struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
	if e := f.rpc(ctx, "tools/call", M{"name": f.Tool, "arguments": in}, &res); e != nil {
		return nil, e
	}
	var x Result
	if res.IsError && len(res.Content) == 1 && (res.Content[0].Text == "ACCESS_DENIED" || res.Content[0].Text == "INVALID_CREDENTIAL") {
		return nil, denied
	}
	if res.IsError || len(res.Content) != 1 || res.Content[0].Type != "text" || json.Unmarshal([]byte(res.Content[0].Text), &x) != nil || x.Status != "SUCCESS" || len(x.Items) > 10 {
		return nil, downstream
	}
	for _, item := range x.Items {
		if item.Requester != who || item.Project != project || item.ID <= 0 || !ticket.ValidTitle(item.Title) {
			return nil, denied
		}
	}
	return x.Items, nil
}
func (a *App) revision(m Manifest, x System) string {
	if m.Remote != "" && (m.Contract == nil || a.sourceFor(m) == nil) {
		return ""
	}
	if m.Contract != nil {
		return a.restRevision(m, x)
	}
	if a.rest[m.System] != nil || a.Backend.Endpoint == "" && m.Source == "" && len(a.rest) > 0 {
		return ""
	}
	parts := []any{m, x, a.Backend.Fingerprint()}
	if x.Zone != a.Backend.Zone {
		b, ok := a.Hub.Route(x.Zone)
		if !ok || b.Environment != x.Environment {
			return ""
		}
		parts = append(parts, b)
	}
	if m.Source != "" {
		f := a.sources[m.Source]
		if f == nil || m.Operation != "list" || len(m.Pin) != 64 || x.Zone != a.Backend.Zone {
			return ""
		}
		parts = append(parts, f.binding())
	} else if m.Pin != "" {
		return ""
	}
	return digest(parts)
}

// Persist drift against this revision only. A new approval is required even if the upstream reverts.
func (a *App) quarantine(ctx context.Context, r Release) error {
	return a.isolate(ctx, r, nil, "federation")
}
func (a *App) isolate(ctx context.Context, r Release, next *contract.Spec, reason string) error {
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return unavailable
	}
	defer tx.Rollback(ctx)
	var s State
	if tx.QueryRow(ctx, "SELECT data FROM control WHERE id=1 FOR UPDATE").Scan(&s) != nil {
		return unavailable
	}
	old := s.Releases[r.ID]
	if old.Status != "approved" && old.Status != "pending" {
		return denied
	}
	detail := M{"source": r.Source, "key": r.key()}
	if old.Remote != "" {
		report := assess(s, old, next, reason)
		var count int
		if tx.QueryRow(ctx, `SELECT count(*) FROM calls WHERE revision=$1 AND status IN ('PENDING_APPROVAL','LEASED','QUEUED','DISPATCHING','UNKNOWN','RUNNING')`, old.ID).Scan(&count) != nil {
			return unavailable
		}
		report.Impact.OpenCalls = &count
		if s.Drifts == nil {
			s.Drifts = map[string]changeReport{}
		}
		s.Drifts[r.ID] = report
		detail["analysis"] = report
		to := audience{}
		for _, sub := range s.Grants {
			if sub.Release == old.ID && (sub.Status == "approved" || sub.Status == "pending") && sub.Expires > report.At.Unix() {
				to.add(sub)
			}
		}
		if a.notifyContract(ctx, tx, old, "", "quarantine", report.Risk, to) != nil {
			return unavailable
		}
	}
	old.Status = "quarantined"
	s.Releases[r.ID] = old
	s.Version++
	if _, e = tx.Exec(ctx, "UPDATE control SET data=$1 WHERE id=1", s); e != nil {
		return unavailable
	}
	action, source := "federation.drift", r.Source
	if r.Remote != "" {
		action, source = "openapi.drift", r.Remote
	}
	detail["source"] = source
	if _, e = tx.Exec(ctx, "INSERT INTO events(actor,action,target,detail) VALUES('gateway',$1,$2,$3)", action, r.ID, detail); e != nil || tx.Commit(ctx) != nil {
		return unavailable
	}
	return denied
}
func (a *App) verifySource(ctx context.Context, r Release) error {
	f := a.sources[r.Source]
	if f == nil {
		return denied
	}
	obs, e := f.inspect(ctx)
	if e == denied || e == nil && obs["pin"] != r.Pin {
		return a.quarantine(ctx, r)
	}
	return e
}
