package pilot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jhzhfree/eac/internal/contract"
)

func TestMCPPageFailure(t *testing.T) {
	for _, mode := range []string{"loop", "limit", "scope", "revoked", "size", "type"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				row := M{"owner": "agent", "site": "ops", "name": "fan"}
				rows := []M{row}
				obj := M{"assets": rows, "next": "one"}
				if mode == "size" {
					obj["assets"] = makeRows(row, 51)
				}
				if n > 1 {
					switch mode {
					case "scope":
						row["owner"] = "other"
					case "type":
						obj["next"] = 123
					case "limit":
						obj["next"] = "two"
					}
				}
				write(w, 200, M{"jsonrpc": "2.0", "id": 1, "result": M{"structuredContent": obj}})
			}))
			defer server.Close()
			f := Source{Origin: server.URL, client: server.Client(), Project: "ops", Pagination: &Pagination{"cursor", "next", 2}, Projection: &contract.MCPProjection{Root: "assets", Many: true, Subject: "owner", Project: "site", Outputs: map[string]contract.Column{"label": {Path: "name", Type: "string"}}}}
			args := M{"code": "A"}
			rows, _, err := f.callRecords(t.Context(), "agent", "", args, func(context.Context) bool { return mode != "revoked" || calls.Load() == 0 })
			if err == nil || rows != nil || len(args) != 1 || calls.Load() > 2 || mode == "scope" && err != denied || mode == "revoked" && calls.Load() != 1 {
				t.Fatal(mode, err)
			}
		})
	}
}
func makeRows(row M, n int) []M {
	rows := make([]M, n)
	for i := range rows {
		rows[i] = row
	}
	return rows
}
