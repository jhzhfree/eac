package pilot

import (
	"encoding/json"
	"github.com/jhzhfree/eac/internal/contract"
	"strings"
	"testing"
	"time"
)

func TestChangeReport(t *testing.T) {
	old := &contract.Spec{Method: "GET", Path: "/assets", Inputs: map[string]contract.Field{"items": {Schema: &contract.Shape{Type: "array", Items: &contract.Shape{Type: "object", Required: []string{"code", "size"}, Properties: map[string]contract.Shape{"size": {Type: "integer"}}}}}}, Outputs: map[string]contract.Column{"label": {Type: "string"}}}
	r := Release{ID: "old", Manifest: Manifest{Contract: old, Service: "inventory", Tool: "read", System: "assets"}}
	var next contract.Spec
	data, _ := json.Marshal(old)
	if json.Unmarshal(data, &next) != nil {
		t.Fatal("clone")
	}
	next.Inputs["items"].Schema.Items.Required = []string{"size", "code"}
	s := State{Active: map[string]string{r.key(): r.ID}, Canaries: map[string]map[string]string{r.key(): {"agent": r.ID}}, Grants: map[string]Subscription{}}
	for name, status := range map[string]string{"live": "approved", "same": "approved", "waiting": "pending", "dead": "revoked", "deny": "approved", "expired": "approved", "other": "approved"} {
		g := Grant{Release: r.ID, Account: "east", Instance: "agent", Expires: time.Now().Unix() + 60, Deny: name == "deny"}
		if name == "expired" {
			g.Expires = 1
		}
		if name == "other" {
			g.Release = "elsewhere"
		}
		s.Grants[name] = Subscription{Grant: g, Status: status}
	}
	compare := func() changeReport { return assess(s, r, &next, "candidate") }
	if c := compare(); c.Total != 0 || c.Risk != "unchanged" {
		t.Fatal(c)
	}
	next.Inputs["page"] = contract.Field{Type: "integer"}
	if c := compare(); c.Total != 1 || c.Risk != "additive" {
		t.Fatal(c)
	}
	next.Inputs["items"].Schema.Items.Properties["size"] = contract.Shape{Type: "string"}
	next.Inputs["items"] = contract.Field{Schema: next.Inputs["items"].Schema, Default: "private-value"}
	delete(next.Outputs, "label")
	c := compare()
	if c.Risk != "breaking" || c.Total != 4 || c.Changes[1].Path != "/inputs/items/schema/items/properties/size/type" || c.Changes[1].Before != "integer" || c.Changes[1].After != "string" {
		t.Fatal(c)
	}
	if c.Impact != (exposure{Active: true, Canary: 1, Instances: 1, Accounts: 1, Pending: 1, Grants: 2}) {
		t.Fatal(c.Impact)
	}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "private-value") {
		t.Fatal("literal leaked")
	}
	s.Releases = map[string]Release{r.ID: r}
	s.Drifts = map[string]changeReport{r.ID: c}
	a := App{Users: map[string]string{"review": "reviewer@other"}}
	a.filter(&s, Actor{"review", "reviewer"})
	if len(s.Drifts) != 0 {
		t.Fatal("scope")
	}
}
