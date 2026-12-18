package pilot

import (
	"testing"
	"time"
)

func TestPolicyRevision(t *testing.T) {
	a := App{Backend: &Backend{Environment: "test"}}
	s := State{Systems: map[string]System{"": {Environment: "test"}}}
	v := Policy{Environment: "test", Organization: "staff", MaxRisk: "R1"}
	run := func(role, action, id string) (M, error) {
		return a.apply(&s, Actor{role, role}, Command{Action: action, Reason: "test", ID: id, Policy: v}, time.Now())
	}
	o, e := run("author", "policyDraft", "")
	if e != nil {
		t.Fatal(e)
	}
	id := o["id"].(string)
	if _, e = run("operator", "policyActivate", id); e == nil {
		t.Fatal("unapproved")
	}
	if _, e = run("reviewer", "policyApprove", id); e != nil {
		t.Fatal(e)
	}
	if _, e = run("operator", "policyActivate", id); e != nil {
		t.Fatal(e)
	}
	if _, e = run("operator", "policyActivate", "invalid"); e == nil || s.PolicyID != id {
		t.Fatal("fallback")
	}
	for _, tc := range []struct {
		org, op string
		ok      bool
	}{{"staff", "list", true}, {"staff", "submit", false}, {"guest", "list", false}} {
		if s.policyAllows(Device{Organization: tc.org}, Release{Manifest: Manifest{Operation: tc.op}, ID: "r"}, Grant{}) != tc.ok {
			t.Fatal(tc)
		}
	}
}

type unavailablePDP struct{}

func (unavailablePDP) Evaluate(Policy, string, Manifest, Grant, System) (bool, error) {
	return true, unavailable
}
func TestDecisionFailure(t *testing.T) {
	p := Policy{Environment: "test", MaxRisk: "R2"}
	id := digest(p)
	s := State{Systems: map[string]System{"it": {Environment: "test"}}, Policies: map[string]PolicyVersion{id: {Rule: p, Approved: true}}, PolicyID: id, evaluator: unavailablePDP{}}
	if s.policyAllows(Device{}, Release{Manifest: Manifest{System: "it", Operation: "list"}}, Grant{}) {
		t.Fatal("unavailable PDP granted access")
	}
}
