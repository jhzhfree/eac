package pilot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestBatchReview(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	a := App{DB: db, Backend: &Backend{Zone: "local", Environment: "test", Writes: true}, Users: map[string]string{"outside": "reviewer@other"}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("setup")
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	x := System{Code: "assets", Zone: "local", Environment: "test"}
	s.Systems[x.Code] = x
	makeRelease := func(doc string) Release {
		m, e := parseDocument(importRequest{Dynamic: true, OperationID: "lookup", Service: "inventory", System: "assets", Document: []byte(doc)})
		if e != nil {
			t.Fatal(e)
		}
		r := Release{Manifest: m, ID: a.revision(m, x), Status: "approved", Author: "publisher"}
		s.Releases[r.ID] = r
		return r
	}
	base := makeRelease(assetDoc)
	next := makeRelease(strings.Replace(assetDoc, "label", "title", 1))
	s.Active[base.key()] = next.ID
	canary := makeRelease(strings.Replace(assetDoc, "label", "caption", 1))
	s.Canaries = map[string]map[string]string{base.key(): {"f": canary.ID, "h": canary.ID}}
	a.Users["local"] = "reviewer@assets"
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		s.Devices[id] = Device{Credential: iam.Credential{PublicKey: "pk", KeyHash: "hash"}}
		g := Subscription{Grant: Grant{Instance: id, Action: "both", Account: "inventory", Release: base.ID, Expires: time.Now().Unix() + 120}, Status: "superseded", Author: id}
		s.Grants["prior"+id] = g
		g.Status = "pending"
		g.Release = s.route(base.key(), id)
		g.ReviewOf = "prior" + id
		s.Grants[id] = g
	}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	c := Command{ID: next.ID, Action: "batchReapprove", Reason: "contract checked"}
	run := func(who string, want error, ids ...string) {
		t.Helper()
		u := Actor{who, "reviewer"}
		c.IDs = ids
		err := a.checkWriteSupport(ctx, u, c)
		if err == nil {
			_, err = a.change(ctx, u, c)
		}
		if err != want {
			t.Fatal(who, ids, err, want)
		}
	}
	run("review", invalid, "a", "a")
	run("review", invalid, make([]string, 51)...)
	run("outside", denied, "a", "b")
	run("publisher", denied, "a", "b")
	run("b", denied, "a", "b")
	run("review", denied, "a", "priorb")
	s, e = a.state(ctx)
	if e != nil || s.Grants["a"].Status != "pending" || s.Version != 0 {
		t.Fatal("partial approval")
	}
	run("review", nil, "a", "b")
	s, e = a.state(ctx)
	if e != nil || s.Grants["a"].Vote == nil || s.Grants["a"].Status != "pending" || s.Grants["b"].Status != "pending" {
		t.Fatal("first vote")
	}
	now := time.Now()
	if a.decision(&s, []string{"a"}, now).Stage != "first" || a.decision(&s, []string{"b", "a"}, now).Stage != "second" || a.decision(&s, []string{"a", "b"}, now.Add(31*time.Minute)).Stage != "first" {
		t.Fatal("vote scope or expiry")
	}
	a.Epoch = "restore"
	if a.decision(&s, []string{"a", "b"}, now).Stage != "first" {
		t.Fatal("restored vote")
	}
	a.Epoch = ""
	c.Version++
	run("review", denied, "a", "b")
	run("independent", nil, "b", "a")
	run("review", conflict, "c", "d")
	c.Version = 2
	c.Action = "batchRefuse"
	run("review", denied, "c", "b")
	run("review", nil, "c", "d")
	s, e = a.state(ctx)
	if e != nil || s.Version != 3 || s.Grants["a"].Status != "approved" || s.Grants["b"].Status != "approved" || s.Grants["c"].Status != "refused" || s.Grants["d"].Status != "refused" {
		t.Fatal("batch state")
	}
	var n int
	if db.QueryRow(ctx, `SELECT count(*) FROM events WHERE target=$1 AND action IN ('batchReapprove','batchRefuse') AND jsonb_array_length(detail->'subscriptions')=2`, next.ID).Scan(&n) != nil || n != 3 {
		t.Fatal("audit")
	}
	c = Command{Version: 3, Action: "batchReapprove", Reason: "checked both", Targets: map[string]string{"e": next.ID, "f": canary.ID}}
	run("local", invalid, "e", "e")
	run("local", invalid, "e", "g")
	run("outside", denied, "e", "f")
	run("f", denied, "e", "f")
	c.ID = next.ID
	run("local", invalid, "e", "f")
	c.ID = ""
	c.Targets["f"] = next.ID
	run("local", denied, "e", "f")
	c.Targets["f"] = canary.ID
	c.IDs = []string{"e", "f"}
	if _, err := a.reviewImpact(ctx, Actor{"outside", "reviewer"}, c); err != denied {
		t.Fatal("preview scope", err)
	}
	report, err := a.reviewImpact(ctx, Actor{"local", "reviewer"}, c)
	if err != nil || report["instances"] != 2 || report["accounts"] != 1 || report["localApprovalAllowed"] != true {
		t.Fatal("preview", err)
	}
	pairs := report["pairs"].([]*reviewPair)
	if report["decision"].(reviewDecision).Required != 2 || pairs[0].Risk != "high" {
		t.Fatal("mixed grade")
	}
	if len(pairs) != 2 || pairs[1].Canary != 1 || pairs[0].Diff.Total == 0 || pairs[1].Target != canary.ID {
		t.Fatal("pair impact")
	}
	run("local", nil, "e", "f")
	if _, err = a.reviewImpact(ctx, Actor{"local", "reviewer"}, c); err != conflict {
		t.Fatal("stale preview", err)
	}
	// Activate a new revision between the two approvals. Another replica
	// must preview the new lifetime and require a fresh first vote.
	c.Version++
	c.ReviewSelection = report["decision"].(reviewDecision).Selection
	baseRules := a.effectiveRules(&s)
	p := baseRules.Rules
	p.VoteMinutes = 7
	draft, err := a.change(ctx, Actor{"owner", "author"}, Command{Version: c.Version, Action: "reviewPolicyDraft", ID: baseRules.ID, ReviewRules: &p, Reason: "new policy"})
	if err != nil {
		t.Fatal(err)
	}
	c.Version++
	for _, step := range []struct{ role, action string }{{"reviewer", "reviewPolicyApprove"}, {"operator", "reviewPolicyActivate"}} {
		if _, err = a.change(ctx, Actor{step.role, step.role}, Command{Action: step.action, ID: draft["id"].(string), Version: c.Version, Reason: "verified"}); err != nil {
			t.Fatal(err)
		}
		c.Version++
	}
	run("independent", conflict, "e", "f")
	replica := App{DB: a.DB, Backend: a.Backend, Users: a.Users, rest: a.rest}
	current, err := replica.reviewImpact(ctx, Actor{"local", "reviewer"}, c)
	if err != nil {
		t.Fatal(err)
	}
	plan := current["decision"].(reviewDecision)
	if plan.Stage != "first" || plan.VoteMinutes != 7 || plan.Selection == c.ReviewSelection || plan.Policy != draft["id"] {
		t.Fatal("policy not applied")
	}
	c.ReviewSelection = plan.Selection
	run("local", nil, "e", "f")
	c.Version++
	run("local", denied, "e", "f")
	run("outside", denied, "e", "f")
	run("independent", nil, "e", "f")
	c.Action = "batchRefuse"
	c.Targets = map[string]string{"g": next.ID, "h": canary.ID}
	run("local", conflict, "g", "h")
	c.Version++
	run("local", nil, "g", "h")
	s, e = a.state(ctx)
	if e != nil || s.Version != 10 || s.Grants["e"].Status != "approved" || s.Grants["f"].Status != "approved" || s.Grants["g"].Status != "refused" || s.Grants["h"].Status != "refused" {
		t.Fatal("mixed state")
	}
	if db.QueryRow(ctx, `SELECT count(*) FROM events WHERE target LIKE 'batch/%' AND detail->'decision'->>'stage'='second' AND detail->'targets'->>'f'=$1 AND detail->'targets'->>'e'=$2`, canary.ID, next.ID).Scan(&n) != nil || n != 1 {
		t.Fatal("mixed audit")
	}
}

func TestReviewGrades(t *testing.T) {
	for _, test := range []struct {
		diff, want                      string
		write, delegate, canary, remote bool
	}{
		{"unknown", "high", false, false, false, false},
		{"review", "medium", false, false, false, false},
		{"additive", "low", false, false, false, false},
		{"unchanged", "high", true, false, false, false},
		{"unchanged", "high", false, true, false, false},
		{"unchanged", "medium", false, false, false, true},
	} {
		if reviewLevel(test.diff, test.write, test.delegate, test.canary, test.remote) != test.want {
			t.Fatal(test)
		}
	}
	a := App{Backend: &Backend{Zone: "local", Environment: "test", Writes: true}}
	if e := a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`); e != nil {
		t.Fatal(e)
	}
	m, e := parseDocument(importRequest{Dynamic: true, OperationID: "lookup", Service: "inventory", System: "assets", Document: []byte(assetDoc)})
	if e != nil {
		t.Fatal(e)
	}
	x := System{Code: "assets", Zone: "local", Environment: "test"}
	prior := Release{Manifest: m, ID: a.revision(m, x)}
	m.Description = "revised"
	next := Release{Manifest: m, ID: a.revision(m, x), Status: "approved", Author: "publisher"}
	now := time.Now()
	g := Grant{Instance: "device", Account: "inventory", Action: "both", Release: prior.ID, Expires: now.Unix() + 120}
	s := State{Systems: map[string]System{x.Code: x}, Devices: map[string]Device{"device": {Credential: iam.Credential{PublicKey: "pk", KeyHash: "hash"}}},
		Releases: map[string]Release{prior.ID: prior, next.ID: next}, Active: map[string]string{next.key(): prior.ID}, Canaries: map[string]map[string]string{next.key(): {"device": next.ID}},
		Grants: map[string]Subscription{"prior": {Grant: g, Status: "superseded", Author: "author"}}}
	g.Release = next.ID
	s.Grants["sub"] = Subscription{Grant: g, ReviewOf: "prior", Author: "author", Status: "pending"}
	c := Command{Action: "reapprove", ID: "sub", Reason: "contract verified", Grant: Grant{Release: next.ID}}
	u := Actor{"reviewer", "reviewer"}
	if _, e = a.apply(&s, u, c, now); e != denied || s.Grants["sub"].Status != "pending" {
		t.Fatal("canary missing acknowledgment")
	}
	c.RiskAccepted = true
	file, _ := filepath.Abs("../../deploy/review-policy.example.json")
	if a.LoadReviewPolicy(file) != nil {
		t.Fatal("policy")
	}
	custom := s
	if _, e = a.apply(&custom, u, c, now); e != conflict {
		t.Fatal("missing preview")
	}
	c.ReviewSelection = a.decision(&custom, []string{"sub"}, now).Selection
	if _, e = a.apply(&custom, u, c, now); e != nil {
		t.Fatal(e)
	}
	vote := custom.Grants["sub"].Vote
	if vote == nil || vote.Until != now.Unix()+900 || custom.Grants["sub"].Status != "pending" {
		t.Fatal("dual approval")
	}
	a.reviewRules.VoteMinutes = 12
	if a.decision(&custom, []string{"sub"}, now).Stage != "first" {
		t.Fatal("stale vote")
	}
	if _, e = a.apply(&custom, Actor{"second", "reviewer"}, c, now); e != conflict {
		t.Fatal("stale preview")
	}
	a.reviewRules = reviewRules{}
	c.ReviewSelection = ""
	copyState := s
	if out, e := a.apply(&copyState, u, c, now); e != nil || out["decision"].(reviewDecision).Risk != "medium" || copyState.Grants["sub"].Status != "approved" {
		t.Fatal("medium", e)
	}
	s.Canaries = nil
	s.Active[next.key()] = next.ID
	c.RiskAccepted = false
	if out, e := a.apply(&s, u, c, now); e != nil || out["decision"].(reviewDecision).Risk != "low" || s.Grants["sub"].Status != "approved" {
		t.Fatal("low", e)
	}
}

func TestReviewPolicyFile(t *testing.T) {
	file, _ := filepath.Abs("../../deploy/review-policy.example.json")
	raw, e := os.ReadFile(file)
	a := App{}
	if e != nil || a.LoadReviewPolicy(file) != nil {
		t.Fatal("load")
	}
	p := a.rules()
	if p.classify("finance", "unchanged", false, false, false, false) != "high" || p.classify("assets", "additive", false, false, false, false) != "medium" || p.classify("assets", "unchanged", false, false, false, true) != "high" || p.classify("assets", "unchanged", true, false, false, false) != "high" {
		t.Fatal("risk floors")
	}
	path := t.TempDir() + "/policy"
	for _, bad := range []string{`{}`, `{"extra":1,` + string(raw)[1:], `{"minimum":"high",` + string(raw)[1:], strings.Replace(string(raw), "15", "31", 1), strings.Replace(string(raw), `"canary": "medium"`, `"canary": "low"`, 1), strings.Replace(string(raw), "finance", "bad system", 1)} {
		if os.WriteFile(path, []byte(bad), 0600) != nil || a.LoadReviewPolicy(path) == nil {
			t.Fatal("unsafe policy", bad)
		}
	}
}
