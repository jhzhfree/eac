package pilot

import (
	"encoding/json"
	"fmt"
	"github.com/jhzhfree/eac/internal/contract"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPStream(t *testing.T) {
	for _, mode := range []string{"ok", "loop", "limit", "duplicate", "truncated", "oversize", "wrongID"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Params struct{ Cursor string } }
				json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				fmt.Fprint(w, ": ping\r\n\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
				if mode == "oversize" {
					fmt.Fprint(w, strings.Repeat(":", 65536))
				}
				page := M{"tools": []M{}, "nextCursor": "page"}
				if body.Params.Cursor != "" || mode == "duplicate" {
					page["tools"] = []M{{"name": "stock", "description": "stock", "annotations": M{"readOnlyHint": true}, "inputSchema": M{"type": "object"}}}
				}
				if body.Params.Cursor == "page" && mode != "loop" {
					delete(page, "nextCursor")
				}
				if mode == "limit" {
					page["nextCursor"] = body.Params.Cursor + "x"
				}
				id := 1
				if mode == "wrongID" {
					id = 2
				}
				b, _ := json.Marshal(page)
				fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\ndata: \"id\":%d,\"result\":%s}\n", id, b)
				if mode != "truncated" {
					fmt.Fprint(w, "\n")
				}
			}))
			defer srv.Close()
			f := Source{Origin: srv.URL, client: srv.Client(), Tool: "stock", Projection: &contract.MCPProjection{}}
			_, err := f.inspect(t.Context())
			if (err == nil) != (mode == "ok") {
				t.Fatal(mode, err)
			}
		})
	}
}
