package pilot

import (
	"encoding/json"
	"fmt"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestMCPSessionResume(t *testing.T) {
	for _, mode := range []string{"ok", "version", "unacknowledged", "noCursor", "expired", "wrongSession", "limit"} {
		t.Run(mode, func(t *testing.T) {
			secret := iam.ID()
			var writes, gets, closed, ready atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if bearer(r) != secret || r.URL.Path != "/mcp" {
					t.Error("binding")
				}
				if r.Header.Get("Mcp-Session-Id") == "" {
					var init struct {
						Method string
						ID     int
					}
					if json.NewDecoder(r.Body).Decode(&init) != nil || init.Method != "initialize" || init.ID != 1 {
						t.Error("init")
					}
					w.Header().Set("Mcp-Session-Id", "session-1")
					version := protocolVersion
					if mode == "version" {
						version = "unsupported"
					}
					write(w, 200, M{"jsonrpc": "2.0", "id": 1, "result": M{"protocolVersion": version, "capabilities": M{"tools": M{}}}})
					return
				}
				if r.Header.Get("Mcp-Session-Id") != "session-1" {
					t.Error("wrong session")
				}
				switch r.Method {
				case "DELETE":
					closed.Add(1)
					w.WriteHeader(204)
				case "POST":
					var message M
					if json.NewDecoder(r.Body).Decode(&message) != nil {
						t.Error("body")
					}
					if message["method"] == "notifications/initialized" {
						if message["id"] != nil {
							t.Error("notification id")
						}
						if mode == "unacknowledged" {
							w.WriteHeader(400)
							return
						}
						ready.Add(1)
						w.WriteHeader(202)
						return
					}
					if ready.Load() != 1 || message["id"] != float64(2) || message["method"] != "tools/call" || r.Header.Get("Idempotency-Key") != "job" {
						t.Error("write")
					}
					writes.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					if mode != "noCursor" {
						fmt.Fprint(w, "id: checkpoint\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
					}
					fmt.Fprint(w, "id: partial\ndata: {")
				case "GET":
					gets.Add(1)
					if r.Header.Get("Last-Event-ID") != "checkpoint" || r.Header.Get("X-EAC-Subject") != "agent" || r.Header.Get("Idempotency-Key") != "" {
						t.Error("resume")
					}
					if mode == "expired" {
						w.WriteHeader(404)
						return
					}
					if mode == "wrongSession" {
						w.Header().Set("Mcp-Session-Id", "other")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if mode == "limit" {
						return
					}
					fmt.Fprint(w, `data: {"jsonrpc":"2.0","id":2,"result":{"structuredContent":{"owner":"agent","site":"ops","requestId":"job","receiptId":5,"name":"fan"}}}`+"\n\n")
				}
			}))
			defer srv.Close()
			f := Source{Token: secret, Path: "/mcp", Origin: srv.URL, client: srv.Client(), Session: true, Approval: true, Project: "ops", Projection: &contract.MCPProjection{Subject: "owner", Project: "site", Outputs: map[string]contract.Column{"label": {Path: "name", Type: "string"}}}}
			_, receipt, e := f.callRecords(t.Context(), "agent", "job", M{}, nil)
			if (e == nil) != (mode == "ok") || mode == "ok" && receipt != 5 || closed.Load() != 1 || writes.Load() > 1 || f.active != nil {
				t.Fatal(mode, e, writes.Load(), closed.Load())
			}
			if mode == "limit" && gets.Load() != 2 || mode == "noCursor" && gets.Load() != 0 || mode == "expired" && gets.Load() != 1 {
				t.Fatal("retries", gets.Load())
			}
		})
	}
}
