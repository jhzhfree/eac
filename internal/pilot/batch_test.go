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
	for _, id := range []string{"a", "b", "c", "d"} {
		s.Devices[id] = Device{Credential: iam.Credential{PublicKey: "pk", KeyHash: "hash"}}
		g := Subscription{Grant: Grant{Instance: id, Action: "both", Account: "inventory", Release: base.ID, Expires: time.Now().Unix() + 120}, Status: "superseded", Author: id}
		s.Grants["prior"+id] = g
		g.Status = "pending"
		g.Release = next.ID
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
}
