package pilot

import (
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"testing"
	"time"
)

func TestReviewedScope(t *testing.T) {
	a := App{Backend: &Backend{Environment: "test", Zone: "desk", Writes: true}, Accounts: map[string]ticket.Account{"team": {Write: true}}}
	s := State{Systems: map[string]System{}, Devices: map[string]Device{"one": {Credential: iam.Credential{KeyHash: "x", PublicKey: "y"}}}, Releases: map[string]Release{}, Active: map[string]string{}, Grants: map[string]Subscription{}, Blocked: map[string]bool{}}
	run := func(role string, c Command) string {
		t.Helper()
		c.Reason = "test"
		o, e := a.apply(&s, Actor{role, role}, c, time.Now())
		if e != nil {
			t.Fatal(c.Action, e)
		}
		return o["id"].(string)
	}
	run("author", Command{Action: "system", System: System{"itsm", "desk", "owner", "ops", "test", "desk"}})
	rel := run("author", Command{Action: "candidate", Manifest: Manifest{System: "itsm", Service: "svc", Tool: "new", Description: "new ticket", Operation: "create", Tag: "IT"}})
	if _, e := a.apply(&s, Actor{"author", "reviewer"}, Command{Action: "approve", ID: rel, Reason: "test"}, time.Now()); e != denied {
		t.Fatal("self approval")
	}
	run("reviewer", Command{Action: "approve", ID: rel})
	run("operator", Command{Action: "activate", ID: rel})
	check := func(id string, want bool) {
		t.Helper()
		_, _, _, got := s.permit(id, "svc/new", "invoke", "", time.Now().Unix())
		if got != want {
			t.Fatal("unexpected permission")
		}
	}
	check("one", false)
	for _, deny := range []bool{false, true} {
		g := run("author", Command{Action: "subscribe", Grant: Grant{"one", rel, "team", "", "both", time.Now().Unix() + 100, deny}})
		run("reviewer", Command{Action: "grant", ID: g})
		check("one", !deny)
		check("two", false)
	}
	run("operator", Command{Action: "activate", ID: rel})
	check("one", false)
}
func TestUntrustedEndpoint(t *testing.T) {
	for _, u := range []string{"http://example.com", "https://x:25", "https://a@b", "https://host/path", "http://tickets:8080"} {
		if (&Backend{Endpoint: u, Network: "10.0.0.0/8", Environment: "production"}).Init() == nil {
			t.Fatal(u)
		}
	}
}

func TestSystemScopeAndGroupSnapshot(t *testing.T) {
	a := App{Users: map[string]string{"alice": "author@desk"}, Accounts: map[string]ticket.Account{"team": {Project: "it"}}}
	actor := Actor{"alice", "author"}
	dev := Device{Organization: "it", Credential: iam.Credential{PublicKey: "valid", KeyHash: "key"}}
	s := State{Releases: map[string]Release{
		"r":     {Manifest: Manifest{System: "desk", Service: "svc", Tool: "list", Operation: "list"}, ID: "r", Status: "approved"},
		"other": {Manifest: Manifest{System: "other"}}},
		Devices: map[string]Device{"one": dev, "two": dev}, Active: map[string]string{"svc/list": "r"}, Grants: map[string]Subscription{}}
	cmd := Command{Action: "subscribe", Organization: "it", Reason: "integration", Grant: Grant{Release: "other", Action: "both", Account: "team", Expires: time.Now().Unix() + 60}}
	if _, err := a.apply(&s, actor, cmd, time.Now()); err != denied {
		t.Fatal("cross-system grant")
	}
	cmd.Grant.Release = "r"
	if _, err := a.apply(&s, actor, cmd, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.Devices["later"] = dev
	if len(s.Grants) != 2 {
		t.Fatal("group must be a snapshot")
	}
	for _, g := range s.Grants {
		if g.Status != "pending" || g.Instance == "later" {
			t.Fatal("auto approval")
		}
	}
	a.filter(&s, actor)
	if len(s.Releases) != 1 {
		t.Fatal("scope filter")
	}
}
