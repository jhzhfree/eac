package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/ticket"
)

func (f *Source) readTickets(ctx context.Context, who, project string, in Input) ([]ticket.Item, error) {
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

// A document is data only. Reject external links, embedded examples, credentials,
// arbitrary extensions and structures the fixed ticket mapping cannot represent.
func inspect(v any, depth int) bool {
	if depth > 16 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, value := range x {
			n := strings.ToLower(k)
			if strings.HasPrefix(n, "x-") || strings.HasPrefix(n, "$") {
				return false
			}
			switch n {
			case "default", "example", "examples", "servers", "security", "securityschemes", "callbacks", "links", "password", "authorization", "secret", "token", "oneof", "anyof", "allof", "items", "webhooks":
				return false
			}
			if !inspect(value, depth+1) {
				return false
			}
		}
	case []any:
		for _, part := range x {
			if !inspect(part, depth+1) {
				return false
			}
		}
	case string:
		if len(x) > 512 || strings.Contains(strings.ToLower(x), "bearer ") {
			return false
		}
	}
	return true
}

func parseTicketDocument(in importRequest) (Manifest, error) {
	if len(in.References) != 0 {
		return Manifest{}, invalid
	}
	var raw map[string]any
	var doc struct {
		OpenAPI string
		Paths   map[string]map[string]struct {
			OperationID string
			Responses   map[string]json.RawMessage
		}
	}
	if !valid(in.Service, in.System, in.OperationID) || len(in.Document) > 30000 || json.Unmarshal(in.Document, &raw) != nil || !inspect(raw, 0) || json.Unmarshal(in.Document, &doc) != nil || !strings.HasPrefix(doc.OpenAPI, "3.") {
		return Manifest{}, invalid
	}
	seen := map[string]bool{}
	var chosen Manifest
	for path, methods := range doc.Paths {
		for method, operation := range methods {
			id := operation.OperationID
			if !valid(id) || seen[id] || len(operation.Responses) == 0 {
				return Manifest{}, invalid
			}
			seen[id] = true
			if id != in.OperationID {
				continue
			}
			if path != "/tickets" || method != "get" && method != "post" {
				return Manifest{}, invalid
			}
			kind := "list"
			if method == "post" {
				kind = "submit"
			}
			chosen = Manifest{System: in.System, Service: in.Service, Tool: id, Operation: kind, Tag: "openapi", Description: "Reviewed ticket operation " + id}
		}
	}
	if chosen.Tool == "" {
		return Manifest{}, invalid
	}
	return chosen, nil
}

// Sandbox has no endpoint or credential fields and never constructs an HTTP request.
func sandbox(body []byte) (M, error) {
	var in struct {
		Profile, Operation string
		Input              Input
	}
	if decode(bytes.NewReader(body), &in) != nil || in.Profile != "sandbox" || risk(in.Operation) == "" || !in.Input.check(in.Operation) {
		return nil, invalid
	}
	x := ticket.Item{ID: 1, Project: "sandbox", Requester: "test-instance", Title: "Sample"}
	if in.Operation != "list" {
		x.Title = in.Input.Title
	}
	return M{"mode": "isolated", "outbound": false, "items": []ticket.Item{x}}, nil
}
func schema(op string) M {
	props := M{"page": M{"type": "integer", "minimum": 0, "maximum": 5}}
	req := []string{}
	if op != "list" {
		props = M{"title": M{"type": "string", "maxLength": 240}, "key": M{"type": "string", "pattern": "^[a-zA-Z0-9_-]{1,64}$"}}
		req = []string{"title", "key"}
	}
	return M{"type": "object", "properties": props, "required": req, "additionalProperties": false}
}

type ticketResult struct {
	Receipt int64         `json:"ticketId,omitempty"`
	Items   []ticket.Item `json:"items,omitempty"`
}

func ticketExample(r Release, in Input) []ticket.Item {
	sample := ticket.Item{ID: 1, Project: "sample", Requester: "sample", Title: "Sample ticket"}
	if r.Operation != "list" {
		sample.Title = in.Title
	}
	return []ticket.Item{sample}
}
func (a *App) ticketReview(s State, r, previous Release, method, risk string) M {
	path := "/tickets"
	zoneName := s.Systems[r.System].Zone
	connector := a.Backend.Fingerprint()
	if b, ok := a.Hub.Route(zoneName); ok {
		connector = b.Profile
	}
	if r.Source != "" {
		path = r.Source
		connector = r.Pin
		if f := a.sources[r.Source]; f != nil {
			path = f.Origin + "/mcp/" + f.Service + "#" + f.Tool
		}
	}
	return M{"risk": risk, "method": method, "path": path, "input": schema(r.Operation),
		"output":  M{"ticketId": "int64", "title": "string", "project": "string", "requester": "string"},
		"mapping": M{"requester": "verified instance or delegate", "project": "approved account", "requestId": "invocationId"},
		"zone":    zoneName, "connectorRevision": connector, "matchesConfiguration": a.current(&s, r),
		"previous": previous.Manifest, "candidate": r.Manifest, "revision": r.ID}
}

func (out ticketResult) recordTicket(info M) { info["ticketId"] = out.Receipt }

func (a *App) dispatchTicketSource(ctx context.Context, f *Source, g Grant, who string, in Input, out *Result, r Release) error {
	items, e := f.readTickets(ctx, who, a.Accounts[g.Account].Project, in)
	if e == denied {
		return a.quarantine(ctx, r)
	}
	if e != nil {
		out.Status = "FAILED"
		return e
	}
	out.Items = items
	out.Status = "SUCCESS"
	return nil
}

func (a *App) dispatchTickets(ctx context.Context, s State, p Identity, key, gid string, g Grant, r Release, who string, in Input, out *Result, check func(context.Context) bool, failures int) error {
	requestID := out.ID

	items, e := a.routed(ctx, s, r, g.Account, who, r.Operation, requestID, in, check)
	// A single read retry must re-check both credential and grant after the first attempt.
	if e == downstream && r.Operation == "list" && ctx.Err() == nil {
		next, err := a.runtimeState(ctx)
		if err != nil {
			return unavailable
		}
		_, approved, _, allowed := next.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
		if !allowed || approved != gid || !p.valid(next) {
			return denied
		}
		items, e = a.routed(ctx, s, r, g.Account, who, r.Operation, requestID, in, check)
	}
	if e == unavailable && s.Systems[r.System].Zone != a.Backend.Zone {
		return unavailable
	}
	if e != nil {
		out.Status = "FAILED"
		if e == downstream {
			a.Cache.Incr(ctx, "failures")
			a.Cache.Expire(ctx, "failures", 15*time.Second)
			if r.Operation != "list" {
				out.Status = "UNKNOWN"
				return nil
			}
		}
		return e
	}
	if failures > 0 {
		a.Cache.Del(ctx, "failures")
	}
	out.Status = "SUCCESS"
	out.Items = items
	if r.Operation != "list" {
		out.Receipt = items[0].ID
	}
	return nil
}
