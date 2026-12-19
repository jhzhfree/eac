package pilot

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/jhzhfree/eac/internal/contract"
)

const (
	sandboxSubject = "test-instance"
	sandboxProject = "sandbox"
	sandboxRequest = "sandbox-request"
)

type simulation struct {
	Profile, Revision, Operation string
	Input, Response              json.RawMessage
}

func (a *App) simulate(ctx context.Context, u Actor, body []byte) (M, error) {
	if u.Role != "author" && u.Role != "reviewer" {
		return nil, denied
	}
	var q simulation
	if !contract.Unique(body, false) || decode(bytes.NewReader(body), &q) != nil || q.Profile != "sandbox" {
		return nil, invalid
	}
	if q.Revision == "" {
		return sandbox(body)
	}
	if q.Operation != "" || len(q.Input) == 0 {
		return nil, invalid
	}
	s, e := a.state(ctx)
	if e != nil {
		return nil, unavailable
	}
	r, ok := s.Releases[q.Revision]
	if !ok || a.scope(u) != "" && a.scope(u) != r.System || r.Status != "pending" && r.Status != "approved" || !a.current(&s, r) {
		return nil, denied
	}
	if r.MCP != nil {
		return q.run(r, contract.ScopeFields{}, a.sources[r.Source].Projection)
	}
	if r.Contract == nil {
		return nil, invalid
	}
	return q.run(r, a.rest[r.System].Scope, nil)
}

// Only a pinned mapping and synthetic identities cross this boundary.
// No HTTP client, business credentials, job queue or invocation ledger.
func (q simulation) run(r Release, scope contract.ScopeFields, p *contract.MCPProjection) (M, error) {
	in, e := r.parseInput(q.Input)
	if e != nil || !r.accepts(in) {
		return nil, invalid
	}
	out := M{"mode": "isolated", "outbound": false, "revision": r.ID, "subject": sandboxSubject, "project": sandboxProject, "requestId": sandboxRequest, "responseChecked": false, "schema": "passed"}
	if p != nil {
		out["source"] = r.Source
		out["arguments"] = in.args
		out["outputSchema"] = p.OutputSchema()
		out["scope"] = M{"subject": p.Subject, "project": p.Project}
		out["root"], out["many"] = p.Root, p.Many
		out["columns"] = p.Outputs
	} else {
		mapped, err := r.Contract.Bind(in.args)
		if err != nil {
			return nil, invalid
		}
		out["method"], out["request"] = r.Contract.Method, mapped
		out["outputSchema"] = r.Contract.OutputSchema()
		out["scope"] = scope
		out["root"], out["many"] = r.Contract.Root, r.Contract.Many
		out["columns"] = r.Contract.Outputs
	}
	if len(q.Response) == 0 {
		return out, nil
	}
	var raw any
	if json.Unmarshal(q.Response, &raw) != nil {
		return nil, invalid
	}
	var rows []M
	if p != nil {
		id := ""
		if r.Operation == "submit" {
			id = sandboxRequest
		}
		var receipt int64
		rows, receipt, e = p.ProjectResponse(raw, sandboxSubject, sandboxProject, id)
		if receipt != 0 {
			out["simulatedReceiptId"] = receipt
		}
	} else {
		var receipt int64
		rows, receipt, e = r.Contract.Project(raw, sandboxSubject, sandboxProject, sandboxRequest, scope)
		if receipt != 0 {
			out["simulatedReceiptId"] = receipt
		}
	}
	if e != nil {
		return nil, invalid
	}
	out["records"], out["responseChecked"] = rows, true
	return out, nil
}
