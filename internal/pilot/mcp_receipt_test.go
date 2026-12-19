package pilot

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMCPReceiptBoundaries(t *testing.T) {
	f := Source{Approval: true, ReceiptTool: "receipt", Tool: "adjust", Project: "ops"}
	hints := M{"readOnlyHint": true}
	tool := M{"name": "receipt", "annotations": hints, "inputSchema": M{"type": "object", "properties": M{"requestId": M{"type": "string"}}, "required": []any{"requestId"}}}
	pin, err := f.receiptPin([]M{tool})
	if err != nil {
		t.Fatal(err)
	}
	tool["description"] = "changed"
	if next, err := f.receiptPin([]M{tool}); err != nil || next == pin {
		t.Fatal("receipt drift")
	}
	if _, err := f.receiptPin([]M{tool, tool}); err == nil {
		t.Fatal("ambiguous receipt")
	}
	hints["readOnlyHint"] = false
	if _, err := f.receiptPin([]M{tool}); err == nil {
		t.Fatal("write tool as receipt")
	}
	for _, tc := range []struct {
		status string
		n      any
		valid  bool
	}{
		{"PENDING", nil, true}, {"FAILED", nil, true}, {"SUCCESS", 71, true}, {"SUCCESS", nil, false}, {"SUCCESS", 1.5, false}, {"SUCCESS", 0, false}, {"FAILED", 1, false}, {"OK", nil, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := M{"requestId": "job", "subject": "agent", "project": "ops", "status": tc.status}
			if tc.n != nil {
				raw["receiptId"] = tc.n
			}
			write(w, 200, M{"jsonrpc": "2.0", "id": 1, "result": M{"structuredContent": raw}})
		}))
		f.client, f.Origin = srv.Client(), srv.URL
		out, err := f.queryReceipt(t.Context(), "agent", "job")
		srv.Close()
		if (err == nil) != tc.valid || tc.valid && out.Status != tc.status {
			t.Fatal(tc, out, err)
		}
	}
}

func TestMCPReceiptRetryLimit(t *testing.T) {
	ctx := t.Context()
	a := App{DB: isolatedDB(t)}
	_, err := a.DB.Exec(ctx, `INSERT INTO calls(id,status,receipt_attempts,receipt_next,receipt_lease,fence) VALUES('job','UNKNOWN',6,now(),now()+interval '25 seconds',7)`)
	if err != nil {
		t.Fatal(err)
	}
	claim := receiptClaim{id: "job", attempt: receiptRetries, fence: 7}
	out, err := a.finishReceipt(ctx, claim, "gateway", receiptOutcome{Status: "PENDING"}, "PENDING", true)
	if err != nil || out["retry"] != false {
		t.Fatal(out, err)
	}
	var paused bool
	if err := a.DB.QueryRow(ctx, `SELECT receipt_next IS NULL AND receipt_lease IS NULL AND status='UNKNOWN' FROM calls WHERE id='job'`).Scan(&paused); err != nil || !paused {
		t.Fatal("exhaustion", err)
	}
}
