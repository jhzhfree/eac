// Package eac implements the stateless EAC REST and MCP clients.
package eac

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// Client is scoped to one service and never follows redirects.
type Client struct {
	base, service, token string
	http                 *http.Client
}

// Result exposes the durable call identity across both protocols.
type Result struct {
	ReceiptID int64           `json:"receiptId"`
	Records   json.RawMessage `json:"records"`
	ID        string          `json:"invocationId"`
	Status    string          `json:"status"`
	TicketID  int64           `json:"ticketId"`
	Items     json.RawMessage `json:"items"`
	Ref       string          `json:"resultRef"`
}

var name = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")
var code = regexp.MustCompile("^[A-Z_]{2,64}$")
var malformed = errors.New("INVALID_RESPONSE")

// New accepts HTTPS origins and a loopback-only development exception.
func New(origin, service, token string, timeout time.Duration) (*Client, error) {
	u, e := url.Parse(origin)
	if e != nil || u.Hostname() == "" || u.User != nil || origin != u.Scheme+"://"+u.Host || u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1") || !name.MatchString(service) || token == "" || timeout <= 0 {
		return nil, errors.New("INVALID_CONFIGURATION")
	}
	return &Client{origin, service, token, &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Call sends one REST or MCP call. Reuse the same key for retries.
func (c *Client) Call(ctx context.Context, protocol, tool string, args map[string]any) (Result, error) {
	var zero Result
	if !name.MatchString(tool) || args == nil || protocol != "rest" && protocol != "mcp" {
		return zero, errors.New("INVALID_ARGUMENT")
	}
	path := "/v1/call/" + c.service + "/" + tool
	payload := args
	if protocol == "mcp" {
		path = "/mcp/" + c.service
		payload = map[string]any{"id": 1, "jsonrpc": "2.0", "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}}
	}
	b, e := json.Marshal(payload)
	if e != nil {
		return zero, errors.New("INVALID_ARGUMENT")
	}
	r, e := http.NewRequestWithContext(ctx, "POST", c.base+path, bytes.NewReader(b))
	if e != nil {
		return zero, errors.New("INVALID_ARGUMENT")
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	resp, e := c.http.Do(r)
	if e != nil {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, errors.New("TRANSPORT_ERROR")
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(raw) > 65536 {
		return zero, malformed
	}
	if resp.StatusCode != 200 && resp.StatusCode != 202 {
		var x struct{ Code string }
		if json.Unmarshal(raw, &x) == nil && code.MatchString(x.Code) {
			return zero, errors.New(x.Code)
		}
		return zero, malformed
	}
	if protocol == "mcp" {
		var x struct {
			ID      int
			JSONRPC string
			Result  struct {
				IsError bool
				Content []struct{ Type, Text string }
			}
		}
		if json.Unmarshal(raw, &x) != nil || x.ID != 1 || x.JSONRPC != "2.0" || len(x.Result.Content) != 1 || x.Result.Content[0].Type != "text" {
			return zero, malformed
		}
		t := x.Result.Content[0].Text
		if x.Result.IsError {
			if code.MatchString(t) {
				return zero, errors.New(t)
			}
			return zero, malformed
		}
		raw = []byte(t)
	}
	var v Result
	if json.Unmarshal(raw, &v) != nil || v.ID == "" || !code.MatchString(v.Status) {
		return zero, malformed
	}
	return v, nil
}
