package pilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/jhzhfree/eac/internal/contract"
)

// The response may be followed by a long-lived stream. Stop at the RPC
// response, never reconnect or replay a POST after an interrupted event.
func rpcResponse(resp *http.Response) ([]byte, error) {
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	r := &io.LimitedReader{R: resp.Body, N: 65537}
	if typ != "text/event-stream" {
		return io.ReadAll(r)
	}
	reader := bufio.NewReader(r)
	var data []byte
	for {
		line, err := reader.ReadString('\n')
		if err != nil || r.N == 0 {
			return nil, downstream
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			if field == "data" {
				data = append(data, strings.TrimPrefix(value, " ")...)
				data = append(data, '\n')
			}
			continue
		}
		if len(bytes.TrimSpace(data)) == 0 {
			data = nil
			continue
		}
		var frame struct {
			ID              json.RawMessage
			Method, JSONRPC string
		}
		if !contract.Unique(data, false) || json.Unmarshal(data, &frame) != nil || frame.JSONRPC != "2.0" {
			return nil, downstream
		}
		if frame.ID != nil {
			return data, nil
		}
		if !strings.HasPrefix(frame.Method, "notifications/") {
			return nil, downstream
		}
		data = nil
	}
}

// Scan every page so a duplicate allowlisted name cannot hide on a later page.
func (f *Source) listTools(ctx context.Context) ([]M, error) {
	params := M{}
	seen := map[string]bool{}
	var tools []M
	for range 8 {
		var page struct {
			Tools      []M
			NextCursor string
		}
		if err := f.rpc(ctx, "tools/list", params, &page); err != nil {
			return nil, err
		}
		if page.Tools == nil || len(tools)+len(page.Tools) > 512 {
			return nil, denied
		}
		tools = append(tools, page.Tools...)
		c := page.NextCursor
		if c == "" {
			return tools, nil
		}
		if len(c) > 1024 || seen[c] {
			return nil, denied
		}
		seen[c] = true
		params["cursor"] = c
	}
	return nil, denied
}
