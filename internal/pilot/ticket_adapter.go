package pilot

import (
	"context"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/ticket"
)

func (f *Source) readTickets(ctx context.Context, who, project string, in Input) ([]ticket.Item, error) {
	var res struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
	if e := f.rpc(ctx, "tools/call", M{"name": f.Tool, "arguments": in}, &res); e != nil {
		return nil, e
	}
	var x Result
	if res.IsError && len(res.Content) == 1 && (res.Content[0].Text == "ACCESS_DENIED" || res.Content[0].Text == "INVALID_CREDENTIAL") {
		return nil, denied
	}
	if res.IsError || len(res.Content) != 1 || res.Content[0].Type != "text" || json.Unmarshal([]byte(res.Content[0].Text), &x) != nil || x.Status != "SUCCESS" || len(x.Items) > 10 {
		return nil, downstream
	}
	for _, item := range x.Items {
		if item.Requester != who || item.Project != project || item.ID <= 0 || !ticket.ValidTitle(item.Title) {
			return nil, denied
		}
	}
	return x.Items, nil
}
