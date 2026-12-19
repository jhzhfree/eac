package pilot

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestReapproval(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	a := App{DB: db, Backend: &Backend{Zone: "local", Environment: "test", Writes: true}, Users: map[string]string{"other": "reviewer@elsewhere"}}
	if e := a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`); e != nil {
		t.Fatal(e)
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	x := System{Code: "assets", Environment: "test", Zone: "local"}
	s.Systems["assets"] = x
	release := func(doc string) Release {
		m, e := parseDocument(importRequest{Dynamic: true, OperationID: "lookup", System: "assets", Service: "inventory", Document: json.RawMessage(doc)})
		if e != nil {
			t.Fatal(e)
		}
		r := Release{Manifest: m, ID: a.revision(m, x), Status: "approved", Author: "publisher"}
		s.Releases[r.ID] = r
		return r
	}
	old, next := release(assetDoc), release(strings.Replace(assetDoc, "label", "title", 1))
	s.Active[old.key()] = old.ID
	expires := time.Now().Unix() + 180
	for _, id := range []string{"one", "two", "expired", "denied", "revoked"} {
		s.Devices[id] = Device{Credential: iam.Credential{PublicKey: "enrolled", KeyHash: "hash"}}
		g := Subscription{Author: id, Status: "approved", Grant: Grant{Instance: id, Action: "both", Account: "inventory", Release: old.ID, Expires: expires}}
		switch id {
		case "one":
			g.Delegate = id
		case "expired":
			g.Expires = 1
		case "denied":
			g.Deny = true
		case "revoked":
			g.Status = "revoked"
		}
		s.Grants[id] = g
	}
	allow := s.Grants["denied"]
	allow.Deny = false
	s.Grants["shadowed"] = allow
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	run := func(user, role, action, id string, grant Grant, want error) M {
		t.Helper()
		c := Command{Action: action, ID: id, Grant: grant, Reason: "test", Version: s.Version}
		var out M
		err := a.checkWriteSupport(ctx, Actor{user, role}, c)
		if err == nil {
			out, err = a.change(ctx, Actor{user, role}, c)
		}
		if err != want {
			t.Fatal(action, user, err, want)
		}
		s, e = a.state(ctx)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	result := run("op", "operator", "canary", next.ID, Grant{Instance: "one"}, nil)
	if result["reapprovals"] != 1 || s.Grants["two"].Status != "approved" || s.Grants["one"].Status != "superseded" {
		t.Fatal("canary")
	}
	inbox, e := a.notices(httptest.NewRequest("GET", "/admin/v1/notifications", nil), Actor{"one", "user"})
	if e != nil || inbox["unread"] != 1 {
		t.Fatal("missing notification", e)
	}
	find := func(source string) string {
		for id, g := range s.Grants {
			if g.ReviewOf == source && g.Status == "pending" {
				return id
			}
		}
		t.Fatal("no reapproval")
		return ""
	}
	fresh := find("one")
	g := s.Grants[fresh]
	if g.Release != next.ID || g.Expires != expires || g.Delegate != "one" || g.Account != "inventory" || g.Action != "both" {
		t.Fatal("scope changed")
	}
	if _, _, _, ok := s.permit("one", next.key(), "invoke", "one", time.Now().Unix()); ok {
		t.Fatal("unreviewed access")
	}
	target := Grant{Release: next.ID}
	run("review", "reviewer", "grant", fresh, target, denied)
	run("one", "reviewer", "reapprove", fresh, target, denied)
	run("publisher", "reviewer", "reapprove", fresh, target, denied)
	run("other", "reviewer", "reapprove", fresh, target, denied)
	run("review", "reviewer", "reapprove", fresh, Grant{Release: old.ID}, denied)
	run("op", "operator", "block", "account/assets/inventory", Grant{}, nil)
	run("review", "reviewer", "reapprove", fresh, target, denied)
	run("op", "operator", "unblock", "account/assets/inventory", Grant{}, nil)
	run("review", "reviewer", "reapprove", fresh, target, nil)
	if s.Grants[fresh].Status != "pending" {
		t.Fatal("single bypass")
	}
	run("review", "reviewer", "reapprove", fresh, target, denied)
	run("independent", "reviewer", "reapprove", fresh, target, nil)
	if _, _, _, ok := s.permit("one", next.key(), "invoke", "one", time.Now().Unix()); !ok {
		t.Fatal("no access")
	}
	result = run("op", "operator", "activate", next.ID, Grant{}, nil)
	if result["reapprovals"] != 1 || s.Grants[fresh].Status != "approved" {
		t.Fatal("rollout")
	}
	second := find("two")
	run("review", "reviewer", "refuse", second, Grant{}, nil)
	run("review", "reviewer", "reapprove", second, target, denied)
	run("one", "user", "withdraw", "one", Grant{}, nil)
	if s.Grants[fresh].Status != "revoked" {
		t.Fatal("withdrawal did not propagate")
	}
	result = run("op", "operator", "activate", old.ID, Grant{}, nil)
	if result["reapprovals"] != 0 || s.Grants["two"].Status == "approved" {
		t.Fatal("rollback restored access")
	}
}
