package pilot

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jhzhfree/eac/internal/zone"
)

// Receipt tools accept exactly one platform-owned correlation parameter.
func (f *Source) receiptPin(tools []M) (string, error) {
	var found M
	for _, tool := range tools {
		if tool["name"] != f.ReceiptTool {
			continue
		}
		meta, _ := tool["annotations"].(M)
		schema, _ := tool["inputSchema"].(M)
		props, _ := schema["properties"].(M)
		prop, _ := props["requestId"].(M)
		required, _ := schema["required"].([]any)
		if found != nil || meta["readOnlyHint"] != true || schema["type"] != "object" || len(props) != 1 || prop["type"] != "string" || len(required) != 1 || required[0] != "requestId" {
			return "", denied
		}
		found = tool
	}
	if found == nil {
		return "", denied
	}
	return digest(found), nil
}

type receiptOutcome struct {
	Status  string `json:"status"`
	Receipt int64  `json:"receiptId,omitempty"`
}

func (o receiptOutcome) valid() bool {
	switch o.Status {
	case "SUCCESS":
		return o.Receipt > 0 && o.Receipt <= 9007199254740991
	case "FAILED", "PENDING":
		return o.Receipt == 0
	}
	return false
}

func (f *Source) queryReceipt(ctx context.Context, who, id string) (receiptOutcome, error) {
	var out receiptOutcome
	if !f.Approval || f.ReceiptTool == "" || f.ReceiptTool == f.Tool || !valid(id, who) {
		return out, denied
	}
	local, err := f.begin(ctx)
	if err != nil {
		return out, err
	}
	defer local.end(ctx)
	raw, err := local.callObject(ctx, f.ReceiptTool, who, "", M{"requestId": id})
	if err != nil {
		return out, err
	}
	if raw["requestId"] != id || raw["subject"] != who || raw["project"] != f.Project {
		return out, denied
	}
	out.Status, _ = raw["status"].(string)
	if n, ok := raw["receiptId"]; ok {
		v, ok := n.(float64)
		if !ok || v != float64(int64(v)) || v <= 0 {
			return receiptOutcome{}, downstream
		}
		out.Receipt = int64(v)
	}
	if !out.valid() {
		return receiptOutcome{}, downstream
	}
	return out, nil
}

func (f *Source) workerReceipt(ctx context.Context, t zone.Task) (zone.Result, error) {
	out, err := f.queryReceipt(ctx, t.Who, t.ID)
	if err == denied {
		return zone.Result{Isolated: true}, nil
	}
	if err != nil {
		return zone.Result{}, err
	}
	raw, err := json.Marshal(out)
	return zone.Result{MCP: raw}, err
}

func (f *Source) routeReceipt(ctx context.Context, x System, r Release, who, id string, check func(context.Context) bool) (receiptOutcome, error) {
	if !check(ctx) {
		return receiptOutcome{}, unavailable
	}
	if f.gateway == nil {
		return f.queryReceipt(ctx, who, id)
	}
	res, err := f.remote(ctx, federationTask{System: x, Manifest: r.Manifest}, id, who, r.ID, "mcp.receipt", check)
	if err != nil {
		return receiptOutcome{}, err
	}
	var out receiptOutcome
	if res.ReceiptID != 0 || res.Records != nil || json.Unmarshal(res.MCP, &out) != nil || !out.valid() {
		return receiptOutcome{}, downstream
	}
	return out, nil
}

// RunMCPReceipts recovers uncertain writes independently of the dispatch loop.
func (a *App) RunMCPReceipts(ctx context.Context) {
	enabled := false
	for _, f := range a.sources {
		if f.ReceiptTool != "" {
			enabled = true
			break
		}
	}
	if !enabled {
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			work, cancel := context.WithTimeout(ctx, 18*time.Second)
			a.recoverMCP(work, "", "gateway")
			cancel()
		}
	}
}
