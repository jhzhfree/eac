package pilot

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	vault := map[string]string{"plat-key": iam.ID(), "fin-key": iam.ID(), "plat-oa-key": iam.ID(), "fin-oa-key": iam.ID()}
	examples, err := filepath.Abs("../../examples")
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "subjects.json")
	profiles := map[string]json.RawMessage{}
	for _, service := range []string{"jira", "oa"} {
		data, err := os.ReadFile(filepath.Join(examples, service, "octop-connectors.json"))
		if err != nil || json.Unmarshal(data, &profiles) != nil {
			t.Fatalf("unable to load %s connector fixture", service)
		}
	}
	config, _ := json.Marshal(profiles)
	credentials, _ := json.Marshal(vault)
	if app.RegisterREST(string(config), string(credentials)) != nil {
		t.Fatal("invalid REST fixtures")
	}
	var mu sync.Mutex
	observed := map[string]map[string]bool{"jira": {}, "oa": {}}
	for _, service := range []string{"jira", "oa"} {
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
				write(w, 200, M{})
				return
			}
			var owners map[string]string
			data, err := os.ReadFile(fixture)
			if err != nil || json.Unmarshal(data, &owners) != nil || owners[project] == "" || subject != owners[project] ||
				vault[keyName(project)] == "" || bearer(r) != vault[keyName(project)] ||
				r.Method != http.MethodGet || r.URL.Query().Get("projectKey") != project {
				t.Errorf("%s received a request outside its approved employee, project or method", service)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mu.Lock()
			observed[service][project] = true
			mu.Unlock()
			if service == "jira" && r.URL.Path == "/issues" {
				key := r.URL.Query().Get("issue")
				if key == "" || key == project+"-42" {
					write(w, 200, M{"items": []M{{"subject": subject, "project": project, "issue_key": project + "-42",
						"summary": project + " fixture issue", "status": "Open", "issue_type": "Task", "internal": "excluded"}}})
					return
				}
			}
			if service == "oa" && r.URL.Path == "/work-orders/"+project+"-42" {
				write(w, 200, M{"subject": subject, "project": project, "orderId": project + "-42",
					"summary": project + " fixture order", "status": "PENDING", "version": 3, "internal": "excluded"})
				return
			}
			if service != "oa" || r.URL.Path != "/work-orders/PLAT-99" || project != "PLAT" {
				t.Errorf("%s received an unexpected target", service)
			}
			w.WriteHeader(http.StatusForbidden)
		}))
		defer upstream.Close()
		for _, account := range app.rest[service].members {
			account.Endpoint, account.backend.client = upstream.URL, upstream.Client()
		}
	}
	workspace := t.TempDir()
	test := exec.CommandContext(t.Context(), python, "-m", "pytest", "-q", "--tb=short", "--show-capture=no", "-p", "no:cacheprovider", "tests/unit/hub/test_eac_live.py")
	test.Dir = checkout
	test.Env = append(os.Environ(),
		"QWENPAW_EAC_TEST_EXAMPLES="+examples, "QWENPAW_EAC_TEST_SUBJECTS="+fixture,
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
}
