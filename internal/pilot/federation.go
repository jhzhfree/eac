package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
)

// Source allows one stateless MCP tool per deployment-owned alias.
type Source struct {
	ReceiptTool                                                          string      `json:"receiptTool,omitempty"`
	Pagination                                                           *Pagination `json:"pagination,omitempty"`
	Session                                                              bool        `json:"session,omitempty"`
	active                                                               *mcpSession
	Approval                                                             bool `json:"approval,omitempty"`
	Zone                                                                 string
	System, Project, Path                                                string
	Projection                                                           *contract.MCPProjection
	Origin, Network, Service, Tool, Account, Token, AuthorizationVersion string
	client                                                               *http.Client
	gateway                                                              *App
	alias                                                                string
}

// RegisterSources binds independent credentials to fixed HTTPS destinations.
func (a *App) RegisterSources(raw string) error {
	var sources map[string]*Source
	if len(raw) > 256<<10 || !contract.Unique([]byte(raw), false) || decode(bytes.NewBufferString(raw), &sources) != nil || len(sources) == 0 || len(sources) > 128 {
		return invalid
	}
	for alias, f := range sources {
		if f == nil || !valid(alias, f.Service, f.Tool, f.AuthorizationVersion) || !valid(f.Account) {
			return invalid
		}
		if f.Approval && (a.Backend == nil || !a.Backend.Writes || f.Projection == nil || f.Projection.Many || f.Projection.Subject == "requestId" || f.Projection.Project == "requestId" || f.Projection.Subject == "receiptId" || f.Projection.Project == "receiptId") {
			return invalid
		}
		if f.Session && f.Projection == nil {
			return invalid
		}
		if f.Pagination != nil && !f.Pagination.valid(f) {
			return invalid
		}
		if f.ReceiptTool != "" && (!f.Approval || !valid(f.ReceiptTool) || f.ReceiptTool == f.Tool) {
			return invalid
		}
		f.alias = alias
		if f.Zone != "" {
			if !valid(f.Zone) || f.Projection == nil || a.Backend == nil {
				return invalid
			}
			if f.Zone != a.Backend.Zone {
				f.gateway = a
			}
		}
		if f.gateway == nil && !validSecret(f.Token) || f.gateway != nil && f.Token != "" {
			return invalid
		}
		if f.Projection != nil {
			if f.Path == "" {
				f.Path = "/mcp/" + f.Service
			}
			if len(f.Path) > 256 || !fixedPath.MatchString(f.Path) || !valid(f.System, f.Project) || !f.Projection.Valid() {
				return invalid
			}
		} else if f.Path != "" || f.System != "" || f.Project != "" || a.Accounts[f.Account].Project == "" {
			return invalid
		}
		b := Backend{Endpoint: f.Origin, Network: f.Network, Environment: "production"}
		if b.Init() != nil {
			return invalid
		}
		if f.gateway == nil {
			f.client = b.client
		}
	}
	a.sources = sources
	return nil
}

func (f *Source) rpc(ctx context.Context, method string, params M, result any) error {
	return f.invoke(ctx, method, params, result, "", "", "")
}
func (f *Source) invoke(ctx context.Context, method string, params M, result any, who, project, id string) error {
	if f.gateway != nil || f.client == nil {
		return denied
	}
	seq := 1
	if f.active != nil {
		f.active.seq++
		seq = f.active.seq
	}
	req, e := f.request(ctx, "POST", M{"jsonrpc": "2.0", "id": seq, "method": method, "params": params}, who, project)
	if e != nil {
		return e
	}
	if id != "" {
		req.GetBody = nil
		req.Header.Set("Idempotency-Key", id)
		req.Header.Set("X-EAC-Request-ID", id)
	}
	resp, e := f.client.Do(req)
	if e != nil {
		return unavailable
	}
	if method == "initialize" {
		sid := resp.Header.Get("Mcp-Session-Id")
		if sid != "" && !headerID(sid) {
			resp.Body.Close()
			return downstream
		}
		f.active.id = sid
	}
	raw, e := f.response(ctx, resp, who, project)
	if e != nil {
		return e
	}
	var x struct {
		ID      int
		JSONRPC string
		Result  json.RawMessage
		Error   any
	}
	if e != nil || len(raw) > 65536 || !contract.Unique(raw, false) || json.Unmarshal(raw, &x) != nil || x.JSONRPC != "2.0" || x.ID != seq || x.Error != nil || json.Unmarshal(x.Result, result) != nil {
		return downstream
	}
	return nil
}

func (f *Source) discover(ctx context.Context) (M, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	f, e := f.begin(ctx)
	if e != nil {
		return nil, e
	}
	defer f.end(ctx)
	tools, e := f.listTools(ctx)
	if e != nil {
		return nil, e
	}
	var tool M
	for _, v := range tools {
		if v["name"] != f.Tool {
			continue
		}
		meta, _ := v["annotations"].(map[string]any)
		description, _ := v["description"].(string)
		if tool != nil || !f.permittedTool(meta) || description == "" || len(description) > 240 || f.Projection == nil && digest(v["inputSchema"]) != digest(schema("list")) {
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
	pin := digest([]any{f.binding(), tool})
	if f.ReceiptTool != "" {
		rp, err := f.receiptPin(tools)
		if err != nil {
			return nil, err
		}
		pin = digest([]string{pin, rp})
	}
	return M{"pin": pin, "description": tool["description"], "inputSchema": tool["inputSchema"]}, nil
}
func (f *Source) inspect(ctx context.Context) (M, error) {
	var tool M
	var err error
	if f.gateway != nil {
		tool, err = f.inspectRemote(ctx)
	} else {
		tool, err = f.discover(ctx)
	}
	if err != nil {
		return nil, err
	}
	obs := M{"pin": tool["pin"], "description": tool["description"], "tool": f.Tool, "origin": f.Origin, "service": f.Service, "account": f.Account, "authorizationVersion": f.AuthorizationVersion, "inputSchema": tool["inputSchema"]}
	if f.Projection != nil {
		shape, e := contract.MCPInput(tool["inputSchema"])
		if e != nil {
			return nil, denied
		}
		if f.Pagination != nil {
			if !f.Pagination.hide(shape) {
				return nil, denied
			}
			obs["pagination"] = f.Pagination
		}
		obs["mcp"] = shape
		obs["receiptTool"] = f.ReceiptTool
		obs["operation"] = f.operation()
		obs["inputSchema"] = shape.FederationSchema(f.Approval)
		obs["outputSchema"] = f.Projection.OutputSchema()
		obs["zone"] = f.Zone
		obs["path"] = f.Path
		obs["system"] = f.System
		obs["projection"] = f.Projection
	}
	return obs, nil
}
func (f *Source) operation() string {
	if f.Approval {
		return "submit"
	}
	return "list"
}

func (f *Source) permittedTool(meta M) bool {
	if f.Approval {
		return meta["readOnlyHint"] == false && meta["idempotentHint"] == true
	}
	return meta["readOnlyHint"] == true
}
func (f *Source) binding() string {
	if f.Session || f.Pagination != nil {
		return digest([]any{"mcp-session", f.routeHash(), digest(f.Token)})
	}
	if f.Approval {
		return digest([]any{"mcp-r2", f.routeHash(), digest(f.Token)})
	}
	if f.Projection != nil {
		return digest([]any{"mcp-v1", f.Origin, f.Path, f.Network, f.Service, f.Tool, f.Account, f.AuthorizationVersion, digest(f.Token), f.System, f.Project, f.Projection})
	}
	return digest([]string{f.Origin, f.Network, f.Service, f.Tool, f.Account, f.AuthorizationVersion, digest(f.Token)})
}

func (a *App) revision(m Manifest, x System) string {
	if m.MCP != nil {
		f := a.sources[m.Source]
		if f == nil || f.Projection == nil || f.System != m.System || x.Environment != a.Backend.Environment || m.Operation != f.operation() || f.Approval && !a.Backend.Writes || m.Contract != nil || m.Remote != "" || len(m.Pin) != 64 {
			return ""
		}
		if f.gateway != nil {
			b, ok := a.Hub.Route(f.Zone)
			if !ok || x.Zone != f.Zone || b.Environment != x.Environment {
				return ""
			}
			return digest([]any{m, x, f.routeHash(), b})
		}
		if x.Zone != a.Backend.Zone {
			return ""
		}
		return digest([]any{m, x, f.binding()})
	}
	if m.Remote != "" && (m.Contract == nil || a.sourceFor(m) == nil) {
		return ""
	}
	if m.Contract != nil {
		return a.restRevision(m, x)
	}
	if a.rest[m.System] != nil || a.Backend.Endpoint == "" && m.Source == "" && (len(a.rest) > 0 || len(a.sources) > 0) {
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
		if f == nil || f.Projection != nil || m.Operation != "list" || len(m.Pin) != 64 || x.Zone != a.Backend.Zone {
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
	if e == denied || e == nil && (obs["pin"] != r.Pin || digest(obs["mcp"]) != digest(r.MCP)) {
		return a.quarantine(ctx, r)
	}
	return e
}

func (f *Source) callRecords(ctx context.Context, who, id string, args M, check func(context.Context) bool) ([]M, int64, error) {
	if !f.Approval {
		id = ""
	} else if !valid(id) {
		return nil, 0, denied
	}
	f, err := f.begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer f.end(ctx)
	return f.collect(ctx, who, id, args, check)
}
func (f *Source) callObject(ctx context.Context, tool, who, id string, args M) (M, error) {
	var res struct {
		IsError    bool
		Structured json.RawMessage `json:"structuredContent"`
		Content    []struct{ Type, Text string }
	}
	if e := f.invoke(ctx, "tools/call", M{"name": tool, "arguments": args}, &res, who, f.Project, id); e != nil {
		return nil, e
	}
	if res.IsError {
		if len(res.Content) == 1 && (res.Content[0].Text == "ACCESS_DENIED" || res.Content[0].Text == "INVALID_CREDENTIAL") {
			return nil, denied
		}
		return nil, downstream
	}
	raw := res.Structured
	if len(raw) == 0 && len(res.Content) == 1 && res.Content[0].Type == "text" {
		raw = []byte(res.Content[0].Text)
	}
	obj, e := contract.MCPRecord(raw)
	if e != nil {
		return nil, downstream
	}
	return obj, nil
}
