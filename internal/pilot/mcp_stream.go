package pilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"

	"strings"

	"github.com/jhzhfree/eac/internal/contract"
)

// Only an event terminated by a blank line advances the resume cursor.
func readEvent(r *io.LimitedReader, last *string) ([]byte, error) {
	next := *last
	reader := bufio.NewReader(r)
	var data []byte
	for {
		line, err := reader.ReadString('\n')
		if err != nil && r.N > 0 {
			return nil, io.ErrUnexpectedEOF
		}
		if r.N == 0 {
			return nil, downstream
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			if field == "id" {
				next = strings.TrimPrefix(value, " ")
				if next != "" && !headerID(next) {
					return nil, downstream
				}
			}
			if field == "data" {
				data = append(data, strings.TrimPrefix(value, " ")...)
				data = append(data, '\n')
			}
			continue
		}
		*last = next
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
