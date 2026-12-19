package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"time"
)

const protocolVersion = "2025-06-18"

type mcpSession struct {
	id  string
	seq int
}

func headerID(id string) bool {
	if len(id) == 0 || len(id) > 512 {
		return false
	}
	for _, c := range id {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

// Sessions belong to one discovery or invocation, never to the shared source.
func (f *Source) begin(ctx context.Context) (*Source, error) {
	if !f.Session {
		return f, nil
	}
	if f.gateway != nil || f.client == nil {
		return nil, denied
	}
	local := *f
	local.active = &mcpSession{}
	var init struct {
		ProtocolVersion string
		Capabilities    struct{ Tools M }
	}
	err := local.rpc(ctx, "initialize", M{"protocolVersion": protocolVersion, "capabilities": M{}, "clientInfo": M{"name": "eac", "version": "1.1"}}, &init)
	if err != nil || init.ProtocolVersion != protocolVersion || init.Capabilities.Tools == nil {
		local.end(ctx)
		if err != nil {
			return nil, err
		}
		return nil, downstream
	}
	req, err := local.request(ctx, "POST", M{"jsonrpc": "2.0", "method": "notifications/initialized"}, "", "")
	if err == nil {
		resp, e := local.client.Do(req)
		if e == nil {
			resp.Body.Close()
			if resp.StatusCode == 202 || resp.StatusCode == 204 {
				return &local, nil
			}
		}
	}
	local.end(ctx)
	return nil, downstream
}

func (f *Source) end(ctx context.Context) {
	if f.active == nil || f.active.id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	req, err := f.request(ctx, "DELETE", nil, "", "")
	if err != nil {
		return
	}
	if resp, err := f.client.Do(req); err == nil {
		resp.Body.Close()
	}
}

func (f *Source) request(ctx context.Context, verb string, body M, who, project string) (*http.Request, error) {
	path := f.Path
	if path == "" {
		path = "/mcp/" + f.Service
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, invalid
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, verb, f.Origin+path, reader)
	if err != nil {
		return nil, invalid
	}
	if who != "" {
		req.Header.Set("X-EAC-Subject", who)
		req.Header.Set("X-EAC-Project", project)
	}
	if f.active != nil && f.active.id != "" {
		req.Header.Set("Mcp-Session-Id", f.active.id)
	}
	req.Header.Set("Authorization", "Bearer "+f.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	if verb == "GET" {
		req.Header.Set("Accept", "text/event-stream")
	}
	req.Header.Set("MCP-Protocol-Version", protocolVersion)
	return req, nil
}

// A lost stream may only be resumed by GET. Never replay tools/call.
func (f *Source) response(ctx context.Context, resp *http.Response, who, project string) ([]byte, error) {
	remaining := int64(65537)
	last := ""
	for attempt := 0; ; attempt++ {
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			resp.Body.Close()
			return nil, denied
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, downstream
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); f.active != nil && sid != "" && sid != f.active.id {
			resp.Body.Close()
			return nil, downstream
		}
		typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		r := &io.LimitedReader{R: resp.Body, N: remaining}
		if typ != "text/event-stream" {
			defer resp.Body.Close()
			if attempt > 0 {
				return nil, downstream
			}
			return io.ReadAll(r)
		}
		data, err := readEvent(r, &last)
		resp.Body.Close()
		remaining = r.N
		if err == nil {
			return data, nil
		}
		if err != io.ErrUnexpectedEOF || last == "" || attempt >= 2 || ctx.Err() != nil {
			return nil, downstream
		}
		req, err := f.request(ctx, "GET", nil, who, project)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Last-Event-ID", last)
		resp, err = f.client.Do(req)
		if err != nil {
			return nil, unavailable
		}
	}
}
