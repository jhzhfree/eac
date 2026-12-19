package pilot

import (
	"github.com/jhzhfree/eac/internal/iam"
	"strings"
	"testing"
	"time"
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
	run("review", conflict, "c", "d")
	c.Version = 1
	c.Action = "batchRefuse"
	run("review", denied, "c", "b")
	run("review", nil, "c", "d")
	s, e = a.state(ctx)
	if e != nil || s.Version != 2 || s.Grants["a"].Status != "approved" || s.Grants["b"].Status != "approved" || s.Grants["c"].Status != "refused" || s.Grants["d"].Status != "refused" {
		t.Fatal("batch state")
	}
	var n int
	if db.QueryRow(ctx, `SELECT count(*) FROM events WHERE target=$1 AND action IN ('batchReapprove','batchRefuse') AND jsonb_array_length(detail->'subscriptions')=2`, next.ID).Scan(&n) != nil || n != 2 {
		t.Fatal("audit")
	}
	c = Command{Version: 2, Action: "batchReapprove", Reason: "checked both", Targets: map[string]string{"e": next.ID, "f": canary.ID}}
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
	if len(pairs) != 2 || pairs[1].Canary != 1 || pairs[0].Diff.Total == 0 || pairs[1].Target != canary.ID {
		t.Fatal("pair impact")
	}
	run("local", nil, "e", "f")
	if _, err = a.reviewImpact(ctx, Actor{"local", "reviewer"}, c); err != conflict {
		t.Fatal("stale preview", err)
	}
	c.Action = "batchRefuse"
	c.Targets = map[string]string{"g": next.ID, "h": canary.ID}
	run("local", conflict, "g", "h")
	c.Version++
	run("local", nil, "g", "h")
	s, e = a.state(ctx)
	if e != nil || s.Version != 4 || s.Grants["e"].Status != "approved" || s.Grants["f"].Status != "approved" || s.Grants["g"].Status != "refused" || s.Grants["h"].Status != "refused" {
		t.Fatal("mixed state")
	}
	if db.QueryRow(ctx, `SELECT count(*) FROM events WHERE target LIKE 'batch/%' AND detail->'targets'->>'f'=$1 AND detail->'targets'->>'e'=$2`, canary.ID, next.ID).Scan(&n) != nil || n != 1 {
		t.Fatal("mixed audit")
	}
}
