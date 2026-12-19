package pilot

import "testing"

func TestReviewLifecycle(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	a := App{DB: db, Users: map[string]string{"local": "author@assets"}}
	replica := App{DB: db}
	author, reviewer, ops := Actor{"alice", "author"}, Actor{"bob", "reviewer"}, Actor{"carol", "operator"}
	state := func() State {
		s, e := replica.state(ctx)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	s := state()
	base := a.effectiveRules(&s)
	p := base.Rules
	p.DualFrom = "medium"
	p.VoteMinutes = 8
	p.Systems = map[string]string{"finance": "high"}
	draft := Command{Version: s.Version, Action: "reviewPolicyDraft", ID: base.ID, ReviewRules: &p, Reason: "change-42"}
	if _, e := a.change(ctx, Actor{"local", "author"}, draft); e != denied {
		t.Fatal("scoped draft", e)
	}
	p.Remote = "low"
	if _, e := a.change(ctx, author, draft); e != invalid {
		t.Fatal("unsafe rule", e)
	}
	p.Remote = "high"
	out, e := a.change(ctx, author, draft)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.change(ctx, author, draft); e != conflict {
		t.Fatal("stale draft")
	}
	id := out["id"].(string)
	s = state()
	if replica.effectiveRules(&s).ID != base.ID {
		t.Fatal("premature change")
	}
	advance := func(actor Actor, action string, want error) {
		t.Helper()
		_, err := a.change(ctx, actor, Command{Version: s.Version, Action: "reviewPolicy" + action, ID: id, Reason: "change-42"})
		if err != want {
			t.Fatal(action, err)
		}
		s = state()
	}
	replica.reviewRules = p
	if _, err := replica.change(ctx, reviewer, Command{Version: s.Version, Action: "reviewPolicyApprove", ID: id, Reason: "drift"}); err != conflict {
		t.Fatal("file drift", err)
	}
	advance(ops, "Activate", denied)
	advance(Actor{"alice", "reviewer"}, "Approve", denied)
	advance(reviewer, "Approve", nil)
	advance(Actor{"bob", "operator"}, "Activate", denied)
	advance(ops, "Activate", nil)
	active := replica.effectiveRules(&s)
	if active.ID != id || active.Rules.VoteMinutes != 8 || s.ReviewPending != nil || s.ReviewPrevious.ID != base.ID {
		t.Fatal("replica saw stale policy")
	}
	draft.ID, draft.Version, draft.ReviewRules = id, s.Version, &s.ReviewPrevious.Rules
	out, e = a.change(ctx, author, draft)
	if e != nil {
		t.Fatal(e)
	}
	id = out["id"].(string)
	s = state()
	advance(reviewer, "Reject", nil)
	if s.ReviewPending != nil || s.ReviewActive.ID != active.ID {
		t.Fatal("reject")
	}
	draft.Version = s.Version
	out, e = a.change(ctx, author, draft)
	if e != nil {
		t.Fatal(e)
	}
	id = out["id"].(string)
	s = state()
	advance(reviewer, "Approve", nil)
	advance(ops, "Activate", nil)
	if s.ReviewActive.ID == base.ID || digest(s.ReviewActive.Rules) != digest(base.Rules) {
		t.Fatal("rollback revision")
	}
	var count int
	if db.QueryRow(ctx, `SELECT count(*) FROM events WHERE action LIKE 'reviewPolicy%' AND detail ? 'policy'`).Scan(&count) != nil || count != 8 {
		t.Fatal("audits", count)
	}
}
