package pilot

import (
	"bytes"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/contract"
	"io"
	"net/http"
	"slices"
	"time"
)

type importRequest struct {
	Remote                       string
	References                   map[string]string
	Dynamic                      bool
	Document                     json.RawMessage
	System, Service, OperationID string
	Version                      int
}

func parseDocument(in importRequest) (Manifest, error) {
	if in.Dynamic {
		spec, e := contract.ImportBundle(in.Document, in.OperationID, in.References)
		if e != nil || !valid(in.Service, in.System, in.OperationID) {
			return Manifest{}, invalid
		}
		return Manifest{System: in.System, Service: in.Service, Tool: in.OperationID, Operation: restOperation(spec), Tag: "openapi", Description: "REST " + in.OperationID, Contract: spec}, nil
	}
	return parseTicketDocument(in)
}
func (a *App) importAPI(r *http.Request, u Actor) (M, error) {
	if u.Role != "author" {
		return nil, denied
	}
	var in importRequest
	raw, err := io.ReadAll(r.Body)
	if err != nil || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &in) != nil {
		return nil, invalid
	}
	preview := r.URL.Path == "/admin/v1/imports/operations"
	if in.Remote != "" {
		d := a.documents[in.Remote]
		scope := a.scope(u)
		if d == nil || d.System != in.System || scope != "" && scope != in.System || len(in.Document) != 0 || in.References != nil || !preview && !slices.Contains(d.Operations, in.OperationID) {
			return nil, denied
		}
		if e := d.fetch(r.Context(), &in); e != nil {
			return nil, e
		}
	} else if len(in.Document) > 0 && in.Document[0] == '"' {
		var source string
		if json.Unmarshal(in.Document, &source) != nil {
			return nil, invalid
		}
		in.Document = json.RawMessage(source)
	}
	if preview {
		ids, e := contract.Operations(in.Document)
		if e != nil {
			return nil, invalid
		}
		if in.Remote != "" {
			ids = slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(a.documents[in.Remote].Operations, id) })
		}
		return M{"operations": ids}, nil
	}
	if a.rest[in.System] != nil {
		in.Dynamic = true
	}
	m, e := parseDocument(in)
	if e != nil {
		return nil, e
	}
	if profile := a.rest[m.System]; profile != nil && m.Contract != nil {
		m.Operation = profile.operation(m.Contract)
	}
	if in.Remote != "" {
		m.Remote = in.Remote
		m.OriginPin = digest(a.documents[in.Remote])
	}
	return a.change(r.Context(), u, Command{imported: true, Action: "candidate", Version: in.Version, Manifest: m, Reason: "OpenAPI import " + digest([]any{string(in.Document), in.References})})
}

// Connector executes an already mapped, approved request in a trusted transport.
type Connector interface {
	Execute(*http.Request) (*http.Response, error)
}

// Execute uses the fixed DNS and redirect policy.
func (b *Backend) Execute(req *http.Request) (*http.Response, error) { return b.client.Do(req) }

func (a *App) assets(s State, p Identity, service, method string, params json.RawMessage) (M, error) {
	var q struct {
		URI, Name string
		Arguments map[string]string
		Meta      M `json:"_meta"`
	}
	if len(params) > 0 && decode(bytes.NewReader(params), &q) != nil {
		return nil, invalid
	}
	resources, prompts := []M{}, []M{}
	for _, tool := range a.catalog(s, p, service, nil) {
		name := tool["name"].(string)
		key := service + "/" + name
		r, _, _, allowed := s.permit(p.ID, key, "invoke", p.Delegate, time.Now().Unix())
		if !allowed || r.Operation != "list" {
			continue
		}
		uri := "eac://contracts/" + key + "/" + r.ID
		resources = append(resources, M{"uri": uri, "name": name, "mimeType": "application/json"})
		prompts = append(prompts, M{"name": name, "description": "Explain the approved read operation"})
		if method == "resources/read" && q.URI == uri {
			data, _ := json.Marshal(M{"revision": r.ID, "tool": name, "inputSchema": tool["inputSchema"], "outputSchema": tool["outputSchema"]})
			return M{"contents": []M{{"uri": uri, "text": string(data), "mimeType": "application/json"}}}, nil
		}
		if method == "prompts/get" && q.Name == name && len(q.Arguments) == 0 {
			return M{"messages": []M{{"role": "user", "content": M{"type": "text", "text": "Use " + name + " to summarize only records accessible to this identity. Do not include credentials."}}}}, nil
		}
	}
	switch method {
	case "resources/list":
		return M{"resources": resources}, nil
	case "prompts/list":
		return M{"prompts": prompts}, nil
	case "resources/templates/list":
		return M{"resourceTemplates": []M{}}, nil
	}
	return nil, denied
}
