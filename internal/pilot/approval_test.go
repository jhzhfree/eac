package pilot

import (
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"

	"sync/atomic"
	"testing"
	"time"
)

func TestDynamicApproval(t *testing.T) {
	t.Run("local", func(t *testing.T) { approvalRun(t, "local") })
	t.Run("worker", func(t *testing.T) { approvalRun(t, "branch") })
}
func approvalRun(t *testing.T, target string) {
	db := isolatedDB(t)
	if os.Getenv("EAC_TEST_REDIS") == "" {
		t.Skip("isolated Redis required")
	}
	ctx := t.Context()
	a := App{Backend: &Backend{Environment: "test", Zone: "local", Writes: true}, DB: db, Cache: redis.NewClient(&redis.Options{Addr: os.Getenv("EAC_TEST_REDIS")}), StorageKey: iam.ID()}
	defer a.Cache.Close()
	secret := iam.ID()
	raw, err := os.ReadFile("../../examples/assets/branch.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)
	if target == "local" {
		cfg = strings.Replace(cfg, `"zone": "branch"`, `"zone": "local"`, 1)
	}
	vault := `{"assetKey":"` + iam.ID() + `","branchKey":"` + secret + `"}`
	executor := &a
	if target != "local" {
		if err := a.RegisterREST(cfg, ""); err != nil {
			t.Fatal(err)
		}
		executor = &App{Backend: &Backend{Environment: "test", Zone: target, Writes: true}}
	}
	if err := executor.RegisterREST(cfg, vault); err != nil {
		t.Fatal(err)
	}
	profile := executor.rest["assets"]
	if profile.member("old") != nil || profile.writes() {
		t.Fatal("access escalation")
	}
	change := M{"change": M{"enabled": true, "parts": []any{M{"label": "battery", "quantity": float64(2)}}}}
	var count atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && r.Method == "GET" {
			write(w, 200, M{})
			return
		}
		count.Add(1)
		var body M
		if r.Method != "PATCH" || r.URL.Path != "/assets/A" || r.Header.Get("X-API-Key") != secret || r.Header.Get("X-EAC-Project") != "branch" || decode(r.Body, &body) != nil || digest(body) != digest(change) {
			t.Error("incorrect account or payload")
		}
		write(w, 200, M{"data": M{"label": "active", "detail": M{"parts": []any{M{"label": "battery", "quantity": 2, "hidden": "filtered"}}}, "requestId": r.Header.Get("Idempotency-Key"), "receiptId": 71, "project": "branch", "subject": "agent"}})
	}))
	defer srv.Close()
	profile.member("east").Endpoint = srv.URL
	profile.backend.client = srv.Client()
	if executor != &a {
		startWorker(t, &a, executor)
		if a.rest["assets"].member("east").secret != "" {
			t.Fatal("gateway secret")
		}
		if err := a.accountProbe(ctx, "assets", a.rest["assets"].member("east")); err != nil {
			t.Fatal(err)
		}
	}
	doc, e := os.ReadFile("../../examples/assets/nested.json")
	if e != nil {
		t.Fatal(e)
	}
	m, e := parseDocument(importRequest{Dynamic: true, System: "assets", Service: "svc", OperationID: "enable", Document: json.RawMessage(doc)})
	if e != nil {
		t.Fatal(e)
	}
	x := System{Code: "assets", Environment: "test", Zone: target}
	if a.revision(m, x) != "" {
		t.Fatal("approval downgrade")
	}
	m.Operation = profile.operation(m.Contract)
	r := Release{Manifest: m, ID: a.revision(m, x), Status: "approved"}
	if r.ID == "" || r.Operation != "submit" {
		t.Fatal("missing R2 route")
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	s.Systems[x.Code] = x
	d := Device{RequireProof: true, Owner: "owner", Credential: iam.Credential{PublicKey: "proof", KeyHash: "hash"}}
	s.Devices["agent"] = d
	s.Releases[r.ID] = r
	s.Active[r.key()] = r.ID
	pol := Policy{Environment: "test", MaxRisk: "R2"}
	s.PolicyID = digest(pol)
	s.Policies = map[string]PolicyVersion{s.PolicyID: {Rule: pol, Approved: true}}
	until := time.Now().Unix() + 300
	s.Grants["grant"] = Subscription{Grant: Grant{Instance: "agent", Account: "east", Action: "both", Release: r.ID, Expires: until}, Status: "approved", Author: "owner"}
	save := func() {
		if _, err := db.Exec(ctx, "UPDATE control SET data=$1", s); err != nil {
			t.Fatal(err)
		}
	}
	save()
	p := Identity{ID: "agent", Until: until, Stamp: digest(d)}
	for i, key := range []string{"ok", "pause", "revoke"} {
		in := Input{Key: key, args: M{"code": "A", "change": change["change"]}}
		out, e := a.call(ctx, p, r.key(), in)
		if e != nil || out.Status != "PENDING_APPROVAL" || count.Load() != int32(min(i, 1)) {
			t.Fatal(out.Status, e)
		}
		jobs, e := a.jobs(ctx, Actor{"review", "reviewer"}, false)
		if e != nil || jobs[0]["arguments"].(M)["code"] != "A" {
			t.Fatal("approval content")
		}
		cmd := decision{ID: out.ID, Digest: jobs[0]["digest"].(string), Action: "approve", Reason: "test"}
		if a.decide(ctx, Actor{"owner", "reviewer"}, cmd) != denied {
			t.Fatal("self approval")
		}
		if err := a.decide(ctx, Actor{"review", "reviewer"}, cmd); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			cmd := Command{Action: "block", ID: accountKey("assets", "east"), Reason: "test"}
			a.Users = map[string]string{"other": "operator@elsewhere", "operator": "operator@assets"}
			if _, err := a.apply(&s, Actor{"other", "operator"}, cmd, time.Now()); err != denied {
				t.Fatal("cross-system block")
			}
			if _, err := a.apply(&s, Actor{"operator", "operator"}, cmd, time.Now()); err != nil {
				t.Fatal(err)
			}
			save()
			if len(a.catalog(s, p, "svc", nil)) != 0 {
				t.Fatal("blocked account discoverable")
			}
			if err := a.accountProbe(ctx, "assets", a.rest["assets"].member("east")); err != denied {
				t.Fatal("blocked probe")
			}
		}
		if i == 2 {
			delete(s.Grants, "grant")
			save()
		}
		if _, err := db.Exec(ctx, "UPDATE calls SET due=now() WHERE id=$1", out.ID); err != nil {
			t.Fatal(err)
		}
		a.work(ctx)
		if count.Load() != 1 {
			t.Fatal("dispatch count")
		}
		if i == 0 {
			result, err := a.status(ctx, p, out.ID)
			if err != nil || result.ReceiptID != 71 || result.Ref == "" {
				t.Fatal(result, err)
			}
			var sealed []byte
			var records json.RawMessage
			if db.QueryRow(ctx, "SELECT result_data FROM calls WHERE id=$1", out.ID).Scan(&sealed) != nil || a.open("result/"+out.ID, sealed, &records) != nil || strings.Contains(string(records), "hidden") || !strings.Contains(string(records), "battery") {
				t.Fatal("result projection")
			}
			dup, err := a.call(ctx, p, r.key(), in)
			if err != nil || dup.ReceiptID != 71 || dup.Receipt != 0 {
				t.Fatal(dup, err)
			}
		} else {
			if i == 1 {
				if _, err := a.apply(&s, Actor{"operator", "operator"}, Command{Action: "unblock", ID: accountKey("assets", "east"), Reason: "test"}, time.Now()); err != nil {
					t.Fatal(err)
				}
				save()
			}
			var status string
			if db.QueryRow(ctx, "SELECT status FROM calls WHERE id=$1", out.ID).Scan(&status) != nil || status != "DENIED" {
				t.Fatal(status)
			}
		}
	}
}
