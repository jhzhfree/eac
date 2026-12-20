package pilot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
)

func TestQwenPawLive(t *testing.T) {
	checkout, cache := os.Getenv("EAC_TEST_QWENPAW_CHECKOUT"), os.Getenv("EAC_TEST_REDIS")
	if checkout == "" || cache == "" {
		t.Skip("requires the QwenPaw checkout and disposable Redis")
	}
	python := os.Getenv("EAC_TEST_QWENPAW_PYTHON")
	if python == "" {
		python = filepath.Join(checkout, ".venv", "bin", "python")
	}
	for _, mode := range []string{"read_only", "processing"} {
		t.Run(mode, func(t *testing.T) {
			qwenPawAcceptance(t, checkout, cache, python, mode == "processing")
		})
	}
}

func qwenPawAcceptance(t *testing.T, checkout, cache, python string, processing bool) {
	t.Helper()
	db := isolatedDB(t)
	gateway := httptest.NewUnstartedServer(nil)
	defer gateway.Close()
	app := App{
		Origin: "https://" + gateway.Listener.Addr().String(), DB: db,
		Cache: redis.NewClient(&redis.Options{Addr: cache}), StorageKey: iam.ID(),
		Backend: &Backend{Zone: "desk", Environment: "test", Writes: true}, Operators: map[string]Actor{},
	}
	defer app.Cache.Close()
	origin := reserveWorkloadOrigin(t)
	secret := base64.RawURLEncoding.EncodeToString([]byte(iam.ID()))
	if err := app.RegisterQwenPaw(origin+"/identity", secret); err != nil {
		t.Fatal(err)
	}
	vault := map[string]string{
		"plat-key": iam.ID(), "fin-key": iam.ID(), "plat-oa-key": iam.ID(), "fin-oa-key": iam.ID(),
		"plat-gitlab-key": iam.ID(), "fin-gitlab-key": iam.ID(),
	}
	examples, err := filepath.Abs("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "subjects.json")
	profiles := map[string]json.RawMessage{}
	for service, platform := range map[string]string{"jira": "octop", "oa": "octop", "gitlab": "qwenpaw"} {
		data, err := os.ReadFile(filepath.Join(examples, service, platform+"-connectors.json"))
		if err != nil || json.Unmarshal(data, &profiles) != nil {
			t.Fatalf("unable to load %s connector fixture", service)
		}
	}
	if processing {
		for _, kind := range []string{"test", "change"} {
			vault["plat-gitlab-"+kind+"-key"] = iam.ID()
			data, err := os.ReadFile(filepath.Join(examples, "gitlab", "qwenpaw-"+kind+"-connectors.json"))
			if err != nil || json.Unmarshal(data, &profiles) != nil {
				t.Fatal("unable to load GitLab delivery connector fixture")
			}
		}
	}
	config, _ := json.Marshal(profiles)
	credentials, _ := json.Marshal(vault)
	if app.RegisterREST(string(config), string(credentials)) != nil {
		t.Fatal("invalid REST fixtures")
	}
	registerQwenPawGitLabFixture(t, &app, vault, fixture)
	var mu sync.Mutex
	observed := map[string]map[string]bool{"jira": {}, "oa": {}}
	type order struct {
		version int64
		status  string
		posts   int
		lookups int
	}
	orders := map[string]*order{}
	for _, key := range []string{"PLAT-42", "PLAT-43", "PLAT-44", "PLAT-45", "PLAT-46", "PLAT-47", "FIN-42"} {
		orders[key] = &order{version: 3, status: "PENDING"}
	}
	receipts := map[string]M{}
	for _, service := range []string{"jira", "oa"} {
		var jiraHandler http.Handler
		if service == "jira" {
			jiraHandler = newQwenPawJiraFixture(t, vault)
		}
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project, subject := r.Header.Get("X-EAC-Project"), r.Header.Get("X-EAC-Subject")
			keyName := func(project string) string {
				prefix := strings.ToLower(project)
				if service == "oa" {
					prefix += "-oa"
				}
				return prefix + "-key"
			}
			if r.Method == http.MethodGet && r.URL.Path == "/health" &&
				(bearer(r) == vault[keyName("PLAT")] || bearer(r) == vault[keyName("FIN")]) {
				if jiraHandler != nil {
					jiraHandler.ServeHTTP(w, r)
				} else {
					write(w, 200, M{})
				}
				return
			}
			var owners map[string]string
			data, err := os.ReadFile(fixture)
			id := r.Header.Get("X-EAC-Request-Id")
			lookup := service == "oa" && r.Method == http.MethodGet && r.URL.Path == "/receipts/"+id
			if err != nil || json.Unmarshal(data, &owners) != nil || owners[project] == "" || subject != owners[project] ||
				vault[keyName(project)] == "" || bearer(r) != vault[keyName(project)] ||
				!oaID.MatchString(id) || !lookup && r.URL.Query().Get("projectKey") != project {
				t.Errorf("%s received a request outside its approved employee, project or method", service)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			observed[service][project] = true
			if jiraHandler != nil {
				jiraHandler.ServeHTTP(w, r)
				return
			}
			if lookup {
				receipt := receipts[id]
				if receipt == nil || receipt["subject"] != subject || receipt["project"] != project {
					t.Error("unscoped OA receipt lookup")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				key := receipt["orderId"].(string)
				orders[key].lookups++
				if key == "PLAT-47" && orders[key].lookups == 1 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if key == "PLAT-47" && orders[key].lookups == 2 {
					receipt = maps.Clone(receipt)
					receipt["orderId"] = "PLAT-46"
				}
				if key == "PLAT-43" && orders[key].lookups == 1 {
					receipt = maps.Clone(receipt)
					receipt["requestId"] = iam.ID()
				}
				write(w, 200, receipt)
				return
			}
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/work-orders/"), "/decisions")
			job := orders[key]
			if service == "oa" && strings.HasPrefix(key, project+"-") && job != nil {
				row := func() M {
					return M{"subject": subject, "project": project, "orderId": key, "summary": project + " fixture order",
						"status": job.status, "version": job.version, "internal": "excluded"}
				}
				if r.Method == http.MethodGet && r.URL.Path == "/work-orders/"+key {
					write(w, 200, row())
					return
				}
				if processing && r.Method == http.MethodPost && r.URL.Path == "/work-orders/"+key+"/decisions" && r.Header.Get("Idempotency-Key") == id {
					job.posts++
					if receipts[id]["outcome"] == "NOT_APPLIED" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					var reviewer string
					if db.QueryRow(r.Context(), "SELECT reviewer FROM calls WHERE id=$1 AND status='DISPATCHING'", id).Scan(&reviewer) != nil || reviewer != "reviewer" {
						t.Error("an OA write bypassed the reviewer")
						w.WriteHeader(http.StatusForbidden)
						return
					}
					var body struct {
						Version int64  `json:"expectedVersion"`
						Action  string `json:"decision"`
						Comment string `json:"comment"`
					}
					if decode(r.Body, &body) != nil || body.Version != job.version || job.status != "PENDING" || body.Comment == "" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					if key == "PLAT-47" && job.posts == 1 {
						receipts[id] = M{
							"requestId": id, "orderId": key, "subject": subject, "project": project,
							"outcome": "NOT_APPLIED",
						}
						panic(http.ErrAbortHandler) // The simulated adapter can later prove this write never applied.
					}
					switch body.Action {
					case "COMPLETE":
						job.status = "COMPLETED"
					case "RETURN":
						job.status = "RETURNED"
					default:
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					job.version++
					receipt := row()
					receipt["receiptId"], receipt["requestId"] = 2000+len(receipts)+1, id
					receipts[id] = receipt
					if key == "PLAT-43" || key == "PLAT-45" {
						panic(http.ErrAbortHandler) // OA commits the work order before the reply is lost.
					}
					write(w, 200, receipt)
					return
				}
			}
			if service != "oa" || r.Method != http.MethodGet || r.URL.Path != "/work-orders/PLAT-99" || project != "PLAT" {
				t.Errorf("%s received an unexpected target or method", service)
			}
			w.WriteHeader(http.StatusForbidden)
		}))
		defer upstream.Close()
		for _, account := range app.rest[service].members {
			account.Endpoint, account.backend.client = upstream.URL, upstream.Client()
		}
	}
	if processing {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			app.RunJobs(ctx)
		}()
		defer func() { cancel(); <-done }()
	}
	workspace := t.TempDir()
	test := exec.CommandContext(t.Context(), python, "-m", "pytest", "-q", "--tb=short", "--show-capture=no", "-p", "no:cacheprovider", "tests/unit/hub/test_eac_live.py")
	test.Dir = checkout
	test.Env = append(os.Environ(),
		"QWENPAW_EAC_TEST_EXAMPLES="+examples, "QWENPAW_EAC_TEST_SUBJECTS="+fixture,
		"QWENPAW_EAC_TEST_PROCESSING="+strconv.FormatBool(processing),
		"QWENPAW_DEPENDENCY_STATE_DIR="+filepath.Join(workspace, "dependencies"),
		"QWENPAW_WORKING_DIR="+filepath.Join(workspace, "qwenpaw"), "PYTHONDONTWRITEBYTECODE=1",
	)
	runWorkloadAcceptance(t, &app, gateway, test, "QWENPAW_EAC_TEST_", origin, secret)
	mu.Lock()
	defer mu.Unlock()
	for service, projects := range observed {
		if !projects["PLAT"] || !projects["FIN"] {
			t.Errorf("%s did not observe a scoped read for both employees", service)
		}
	}
	for key, job := range orders {
		want := 0
		if processing && (key == "PLAT-42" || key == "PLAT-43" || key == "PLAT-45" || key == "PLAT-46" || key == "PLAT-47") {
			want = 1
		}
		attempts := want
		if processing && key == "PLAT-47" {
			attempts++
		}
		if job.posts != attempts || job.version != 3+int64(want) {
			t.Errorf("%s: observed %d POSTs and version %d", key, job.posts, job.version)
		}
	}
	if processing && (orders["PLAT-42"].lookups != 0 || orders["PLAT-43"].lookups < 2 || orders["PLAT-45"].lookups != 1) {
		t.Fatal("the fixture did not observe the expected receipt reconciliations")
	}
}
