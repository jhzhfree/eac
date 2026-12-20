package pilot

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
)

func TestOctopOALive(t *testing.T) {
	checkout, cache := os.Getenv("EAC_TEST_OCTOP_CHECKOUT"), os.Getenv("EAC_TEST_REDIS")
	if checkout == "" || cache == "" {
		t.Skip("requires the Octop checkout and disposable Redis")
	}
	db := isolatedDB(t)
	gateway := httptest.NewUnstartedServer(nil)
	defer gateway.Close()
	app := App{
		Origin: "https://" + gateway.Listener.Addr().String(), DB: db,
		Cache: redis.NewClient(&redis.Options{Addr: cache}), StorageKey: iam.ID(),
		Backend: &Backend{Zone: "desk", Environment: "test", Writes: true}, Operators: map[string]Actor{},
	}
	defer app.Cache.Close()
	octopOrigin := reserveWorkloadOrigin(t)
	secret := base64.RawURLEncoding.EncodeToString([]byte(iam.ID()))
	if err := app.RegisterOctopOA(octopOrigin+"/identity", secret); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"plat-oa-key": iam.ID(), "fin-oa-key": iam.ID()}
	var mu sync.Mutex
	type order struct {
		owner       string
		version     int64
		status      string
		postCount   int
		readReceipt int
	}
	orders := map[string]*order{
		"PLAT-42": {owner: "octop-employee-2", version: 1, status: "OPEN"},
		"PLAT-43": {owner: "octop-employee-2", version: 1, status: "OPEN"},
		"PLAT-44": {owner: "octop-employee-2", version: 1, status: "OPEN"},
		"PLAT-45": {owner: "octop-employee-2", version: 1, status: "OPEN"},
		"PLAT-99": {owner: "octop-employee-999", version: 1, status: "OPEN"},
		"FIN-42":  {owner: "octop-employee-3", version: 1, status: "OPEN"},
	}
	receipts := map[string]M{}
	oaSecret := func(project string) string { return secrets[strings.ToLower(project)+"-oa-key"] }
	oa := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health" &&
			(bearer(r) == secrets["plat-oa-key"] || bearer(r) == secrets["fin-oa-key"]) {
			write(w, 200, M{})
			return
		}
		project, subject, id := r.Header.Get("X-EAC-Project"), r.Header.Get("X-EAC-Subject"), r.Header.Get("X-EAC-Request-Id")
		if oaSecret(project) == "" || bearer(r) != oaSecret(project) || !oaID.MatchString(id) {
			t.Error("OA received missing or mismatched project credentials")
			w.WriteHeader(403)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/receipts/"+id {
			receipt := receipts[id]
			if receipt == nil || receipt["subject"] != subject || receipt["project"] != project {
				w.WriteHeader(403)
				return
			}
			key := receipt["orderId"].(string)
			orders[key].readReceipt++
			if key == "PLAT-43" && orders[key].readReceipt == 1 {
				bad := M{}
				for k, v := range receipt {
					bad[k] = v
				}
				bad["requestId"] = iam.ID()
				write(w, 200, bad)
				return
			}
			write(w, 200, receipt)
			return
		}
		key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/work-orders/"), "/decisions")
		job := orders[key]
		if !strings.HasPrefix(key, project+"-") || r.URL.Query().Get("projectKey") != project || job == nil {
			t.Error("an out-of-project request reached OA")
			w.WriteHeader(403)
			return
		}
		if subject != job.owner {
			if key != "PLAT-99" || r.Method != http.MethodGet {
				t.Error("OA received an unexpected employee scope")
			}
			w.WriteHeader(403)
			return
		}
		row := func() M {
			return M{"orderId": key, "summary": key + " OA work order", "status": job.status, "version": job.version,
				"subject": subject, "project": project, "internalNotes": "excluded"}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/work-orders/"+key {
			write(w, 200, row())
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/work-orders/"+key+"/decisions" || r.Header.Get("Idempotency-Key") != id {
			t.Error("unexpected OA write contract")
			w.WriteHeader(403)
			return
		}
		job.postCount++
		if existing := receipts[id]; existing != nil {
			write(w, 200, existing)
			return
		}
		var reviewer string
		if db.QueryRow(r.Context(), "SELECT reviewer FROM calls WHERE id=$1 AND status='DISPATCHING'", id).Scan(&reviewer) != nil || reviewer != "reviewer" {
			t.Error("OA write reached the connector without independent review")
			w.WriteHeader(403)
			return
		}
		var decision struct {
			Version int64  `json:"expectedVersion"`
			Action  string `json:"decision"`
			Comment string `json:"comment"`
		}
		if decode(r.Body, &decision) != nil || decision.Version != job.version || job.status != "OPEN" || decision.Comment == "" {
			w.WriteHeader(409)
			return
		}
		switch decision.Action {
		case "COMPLETE":
			job.status = "COMPLETED"
		case "RETURN":
			job.status = "RETURNED"
		default:
			w.WriteHeader(400)
			return
		}
		job.version++
		receipt := row()
		receipt["receiptId"], receipt["requestId"] = 1000+len(receipts)+1, id
		receipts[id] = receipt
		if key == "PLAT-43" || key == "PLAT-45" {
			panic(http.ErrAbortHandler) // Commit the work order and receipt before losing the response.
		}
		write(w, 200, receipt)
	}))
	defer oa.Close()
	registerOctopFixture(t, &app, oa, secrets, "oa")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.RunJobs(ctx)
	}()
	defer func() { cancel(); <-done }()
	runOctopAcceptance(t, &app, gateway, checkout, octopOrigin, secret, "test_eac_oa_live.py")
	mu.Lock()
	defer mu.Unlock()
	if len(receipts) != 3 {
		t.Fatalf("want three committed OA receipts, got %d", len(receipts))
	}
	for key, job := range orders {
		want := 0
		if key == "PLAT-42" || key == "PLAT-43" || key == "PLAT-45" {
			want = 1
		}
		if job.postCount != want || job.version != int64(1+want) {
			t.Errorf("%s: observed %d POSTs and version %d", key, job.postCount, job.version)
		}
	}
	if orders["PLAT-42"].readReceipt != 0 || orders["PLAT-43"].readReceipt < 2 || orders["PLAT-45"].readReceipt != 1 {
		t.Fatal("the fixture did not observe the expected receipt lookups")
	}
}
