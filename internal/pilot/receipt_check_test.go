package pilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestReceiptReconcile(t *testing.T) {
	ctx := t.Context()
	a := App{DB: isolatedDB(t)}
	token := iam.ID()
	key := t.TempDir() + "/key"
	if os.WriteFile(key, []byte(token), 0600) != nil {
		t.Fatal("token")
	}
	c := deliveryChannel{Kind: "webhook", System: "assets", Endpoint: "https://hooks.example", Network: "10.0.0.0/8", Path: "/events", TokenFile: key, RequireReceipt: true, ReceiptPath: "/receipts"}
	cfg, _ := json.Marshal(map[string]deliveryChannel{"events": c})
	if a.RegisterChannels(string(cfg)) != nil {
		t.Fatal("config")
	}
	var sends, checks, mode atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != token {
			t.Error("auth")
			return
		}
		if r.Method == "POST" {
			sends.Add(1)
			if mode.Load() == 4 {
				write(w, 200, M{"id": r.Header.Get("Idempotency-Key"), "receipt": "original"})
				return
			}
			w.WriteHeader(503)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/receipts/")
		if len(id) != 36 {
			t.Error("path")
		}
		checks.Add(1)
		switch mode.Load() {
		case 0:
			w.WriteHeader(404)
		case 1:
			write(w, 200, M{"id": "wrong", "receipt": "secret"})
		case 2:
			write(w, 200, M{"id": id, "receipt": "confirmed"})
		case 3:
			write(w, 404, M{"id": id, "missing": true})
		case 4:
			write(w, 200, M{"id": id, "receipt": "other"})
		case 5:
			write(w, 200, M{"id": id, "receipt": "original"})
		}
	}))
	defer server.Close()
	ch := a.channels["events"]
	ch.backend.Endpoint = server.URL
	ch.backend.client.Transport = server.Client().Transport
	enqueue := func() {
		tx, e := a.DB.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		if a.notifyContract(ctx, tx, Release{ID: "old", Manifest: Manifest{System: "assets", Tool: "lookup"}}, "new", "activate", "review", audience{}) != nil || tx.Commit(ctx) != nil {
			t.Fatal("enqueue")
		}
		if more, e := a.deliverOne(ctx); e != nil || !more {
			t.Fatal("send", e)
		}
	}
	run := func(m int32, want string) {
		mode.Store(m)
		if _, e := a.DB.Exec(ctx, "UPDATE eac_delivery SET due=now(),receipt_due=now() WHERE receipt_due IS NOT NULL"); e != nil {
			t.Fatal(e)
		}
		before := checks.Load()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if _, e := a.checkReceipt(ctx); e != nil {
					t.Error(e)
				}
			})
		}
		wg.Wait()
		var n int
		if e := a.DB.QueryRow(ctx, "SELECT count(*) FROM eac_delivery WHERE receipt_state=$1", want).Scan(&n); e != nil || n != 1 || checks.Load() != before+1 {
			t.Fatal("state", want, n, checks.Load(), e)
		}
		if want != "missing" {
			if more, e := a.deliverOne(ctx); more || e != nil {
				t.Fatal("unsafe replay", e)
			}
		}
	}
	enqueue()
	run(0, "unavailable")
	run(1, "mismatch")
	list, e := a.deliveries(httptest.NewRequest("GET", "/?status=anomalies", nil), Actor{"ops", "operator"})
	raw, _ := json.Marshal(list)
	if e != nil || !strings.Contains(string(raw), "mismatch") || strings.Contains(string(raw), "secret") {
		t.Fatal("anomaly list")
	}
	var version int64
	var notice string
	if e := a.DB.QueryRow(ctx, "SELECT notice::text,receipt_version FROM eac_delivery").Scan(&notice, &version); e != nil {
		t.Fatal(e)
	}
	a.Users = map[string]string{"other": "operator@hr", "ops": "operator@assets"}
	resolve := func(actor Actor, action string, v int64) error {
		body, _ := json.Marshal(M{"notice": notice, "channel": "events", "action": action, "version": v, "reason": "case-1"})
		_, err := a.deliveries(httptest.NewRequest("POST", "/admin/v1/deliveries/resolve", strings.NewReader(string(body))), actor)
		return err
	}
	ops := Actor{"ops", "operator"}
	if resolve(Actor{"other", "operator"}, "hold", version) != conflict || resolve(Actor{"audit", "auditor"}, "hold", version) != denied || resolve(ops, "confirm", version) != invalid {
		t.Fatal("unsafe action")
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- resolve(ops, "hold", version) }()
	}
	x, y := <-results, <-results
	if !(x == nil && y == conflict || x == conflict && y == nil) {
		t.Fatal("concurrent hold", x, y)
	}
	if more, e := a.checkReceipt(ctx); more || e != nil {
		t.Fatal("held check")
	}
	if more, e := a.deliverOne(ctx); more || e != nil {
		t.Fatal("held send")
	}
	if resolve(ops, "recheck", version) != conflict {
		t.Fatal("stale")
	}
	if e := resolve(ops, "recheck", version+1); e != nil {
		t.Fatal(e)
	}
	var audits int
	if a.DB.QueryRow(ctx, "SELECT count(*) FROM events WHERE action='contract.receipt.resolve' AND target=$1", notice).Scan(&audits) != nil || audits != 2 {
		t.Fatal("audit")
	}
	run(2, "recovered")
	if sends.Load() != 1 {
		t.Fatal("duplicate effect")
	}
	enqueue()
	run(3, "missing")
	mode.Store(4)
	if more, e := a.deliverOne(ctx); !more || e != nil {
		t.Fatal("missing compensation", e)
	}
	run(4, "mismatch")
	run(5, "matched")
	var n int
	if a.DB.QueryRow(ctx, "SELECT count(*) FROM eac_delivery WHERE sent IS NOT NULL AND receipt_hash IS NOT NULL").Scan(&n) != nil || n != 2 || sends.Load() != 3 {
		t.Fatal("receipts", n)
	}
	mode.Store(0)
	enqueue()
	run(2, "mismatch")
	if sends.Load() != 4 {
		t.Fatal("receipt reuse replayed")
	}

}

func TestReceiptBatch(t *testing.T) {
	a := App{DB: isolatedDB(t), Users: map[string]string{"ops": "operator@assets"}}
	ctx := t.Context()
	var id string
	if err := a.DB.QueryRow(ctx, `INSERT INTO eac_notice(system,kind,tool,previous,revision,risk,audience) VALUES('assets','activate','lookup','a','b','review','{}') RETURNING id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(ctx, `INSERT INTO eac_delivery(notice,channel,pin,receipt_state) VALUES($1,'alpha','pin','mismatch'),($1,'beta','pin','unavailable')`, id); err != nil {
		t.Fatal(err)
	}
	run := func(actor Actor, action string, items ...M) error {
		body, _ := json.Marshal(M{"items": items, "action": action, "reason": "INC-42"})
		_, err := a.deliveries(httptest.NewRequest("POST", "/admin/v1/deliveries/resolve-batch", strings.NewReader(string(body))), actor)
		return err
	}
	x, y := M{"notice": id, "channel": "alpha", "version": 0}, M{"notice": id, "channel": "beta", "version": 9}
	ops := Actor{"ops", "operator"}
	if run(ops, "hold", x, x) != invalid || run(ops, "hold") != invalid || run(ops, "hold", make([]M, 51)...) != invalid || run(Actor{"audit", "auditor"}, "hold", x, y) != denied {
		t.Fatal("validation")
	}
	if run(ops, "hold", x, y) != conflict {
		t.Fatal("stale")
	}
	y["version"] = 0
	if _, err := a.DB.Exec(ctx, `WITH n AS (INSERT INTO eac_notice(system,kind,tool,previous,revision,risk,audience) VALUES('other','activate','lookup','a','b','review','{}') RETURNING id)
 INSERT INTO eac_delivery(notice,channel,pin,receipt_state) SELECT id,'other','pin','mismatch' FROM n`); err != nil {
		t.Fatal(err)
	}
	var outside string
	if e := a.DB.QueryRow(ctx, "SELECT notice::text FROM eac_delivery WHERE channel='other'").Scan(&outside); e != nil {
		t.Fatal(e)
	}
	if run(ops, "hold", x, M{"notice": outside, "channel": "other", "version": 0}) != conflict {
		t.Fatal("mixed scope")
	}
	results := make(chan error, 2)
	go func() { results <- run(ops, "hold", x, y) }()
	go func() { results <- run(ops, "hold", y, x) }()
	first, second := <-results, <-results
	if !(first == nil && second == conflict || first == conflict && second == nil) {
		t.Fatal(first, second)
	}
	var total, groups int
	if a.DB.QueryRow(ctx, `SELECT count(*),count(distinct detail->>'batch') FROM events WHERE action='contract.receipt.resolve'`).Scan(&total, &groups) != nil || total != 2 || groups != 1 {
		t.Fatal("partial audit", total, groups)
	}
	x["version"], y["version"] = 1, 1
	if e := run(ops, "recheck", x, y); e != nil {
		t.Fatal(e)
	}
	if a.DB.QueryRow(ctx, `SELECT count(*) FROM eac_delivery WHERE sent IS NULL AND receipt_state='checking' AND receipt_version=2 AND receipt_due<=now()`).Scan(&total) != nil || total != 2 {
		t.Fatal("recheck")
	}
}
