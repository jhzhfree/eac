package pilot

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/jira"
	"github.com/redis/go-redis/v9"
)

// TestOctopJiraLive starts EAC and a scoped Jira fixture, then runs Octop's real
// workload issuer, private expert tools and admin endpoints against EAC over TLS.
func TestOctopJiraLive(t *testing.T) {
	checkout := os.Getenv("EAC_TEST_OCTOP_CHECKOUT")
	cache := os.Getenv("EAC_TEST_REDIS")
	if checkout == "" || cache == "" {
		t.Skip("requires the Octop checkout and disposable Redis")
	}
	db := isolatedDB(t)
	octopOrigin := reserveWorkloadOrigin(t)
	secret := base64.RawURLEncoding.EncodeToString([]byte(iam.ID()))
	secrets := map[string]string{"plat-key": iam.ID(), "fin-key": iam.ID()}
	var mu sync.Mutex
	observed := map[string]map[string]bool{}
	jira := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project, subject := r.Header.Get("X-EAC-Project"), r.Header.Get("X-EAC-Subject")
		key := r.URL.Query().Get("issue")
		if r.Method != http.MethodGet || !strings.HasPrefix(subject, "octop-employee-") ||
			secrets[strings.ToLower(project)+"-key"] == "" || bearer(r) != secrets[strings.ToLower(project)+"-key"] ||
			r.URL.Query().Get("projectKey") != project || key != "" && !jira.IssueInProject(key, project) {
			t.Errorf("Jira received a request outside its published employee and project scope")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mu.Lock()
		if observed[project] == nil {
			observed[project] = map[string]bool{}
		}
		observed[project][subject] = true
		mu.Unlock()
		if key == "" {
			key = project + "-42"
		}
		write(w, 200, M{"items": []M{{"subject": subject, "project": project, "issue_key": key,
			"summary": project + " fixture issue", "status": "In Progress", "issue_type": "Task", "private": "excluded"}}})
	}))
	defer jira.Close()
	gateway := httptest.NewUnstartedServer(nil)
	defer gateway.Close()
	app := App{
		Origin: "https://" + gateway.Listener.Addr().String(), DB: db,
		Cache:   redis.NewClient(&redis.Options{Addr: cache}),
		Backend: &Backend{Zone: "desk", Environment: "test"}, Operators: map[string]Actor{},
	}
	defer app.Cache.Close()
	if err := app.RegisterOctopJira(octopOrigin+"/identity", secret); err != nil {
		t.Fatal(err)
	}
	registerOctopFixture(t, &app, jira, secrets, "jira")
	runOctopAcceptance(t, &app, gateway, checkout, octopOrigin, secret, "test_eac_jira_live.py")
	mu.Lock()
	defer mu.Unlock()
	if len(observed["PLAT"]) != 1 || len(observed["FIN"]) != 1 {
		t.Fatalf("expected one distinct employee per Jira project: %v", observed)
	}
	for subject := range observed["PLAT"] {
		if observed["FIN"][subject] {
			t.Fatal("one employee reached both Jira accounts")
		}
	}
}

func reserveWorkloadOrigin(t *testing.T) string {
	t.Helper()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()
	return "https://" + reserved.Addr().String()
}

func runOctopAcceptance(t *testing.T, app *App, gateway *httptest.Server, checkout, octopOrigin, secret, filename string) {
	t.Helper()
	test := exec.CommandContext(t.Context(), "uv", "run", "--no-sync", "pytest", "-q", "--tb=short", "--show-capture=no", "-p", "no:cacheprovider", "tests/integration/"+filename)
	test.Dir = checkout
	runWorkloadAcceptance(t, app, gateway, test, "OCTOP_EAC_TEST_", octopOrigin, secret)
}

func runWorkloadAcceptance(t *testing.T, app *App, gateway *httptest.Server, test *exec.Cmd, prefix, origin, secret string) {
	t.Helper()
	if test.Env == nil {
		test.Env = os.Environ()
	}
	test.Env = append(test.Env,
		prefix+"ORIGIN="+origin, prefix+"GATEWAY="+app.Origin,
		prefix+"STATUS_SECRET="+secret,
	)
	for _, role := range []string{"author", "operator", "reviewer"} {
		key := iam.ID()
		app.Operators[key] = Actor{ID: role, Role: role}
		test.Env = append(test.Env, prefix+strings.ToUpper(role)+"="+key)
	}
	gateway.Config.Handler = app.Handler(t.TempDir())
	gateway.StartTLS()
	for _, auth := range []*workloadAuth{app.octopJira, app.octopOA, app.qwenPawJira, app.qwenPawOA, app.qwenPawGitLab, app.qwenPawGitLabTest, app.qwenPawGitLabChange} {
		if auth != nil {
			auth.client.Transport = gateway.Client().Transport
		}
	}

	certFile := filepath.Join(t.TempDir(), "localhost.crt")
	keyFile := filepath.Join(filepath.Dir(certFile), "localhost.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(gateway.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	test.Env = append(test.Env, prefix+"CERT="+certFile, prefix+"KEY="+keyFile)
	output, err := test.CombinedOutput()
	if err != nil {
		t.Fatalf("workload acceptance failed: %v\n%s", err, output)
	}
	t.Logf("workload acceptance: %s", output)
}

func registerOctopFixture(t *testing.T, app *App, upstream *httptest.Server, secrets map[string]string, service string) {
	t.Helper()
	dir := "../../examples/" + service + "/"
	config, err := os.ReadFile(dir + "octop-connectors.json")
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := json.Marshal(secrets)
	if err := app.RegisterREST(string(config), string(vault)); err != nil {
		t.Fatal(err)
	}
	for _, account := range app.rest[service].members {
		account.Endpoint, account.backend.client = upstream.URL, upstream.Client()
	}
	version := 0
	command := func(role string, c Command) M {
		t.Helper()
		c.Version, c.Reason = version, "isolated Octop acceptance"
		actor := Actor{role, role}
		if err := app.checkWriteSupport(t.Context(), actor, c); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		out, err := app.change(t.Context(), actor, c)
		if err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		version++
		return out
	}
	command("author", Command{Action: "system", System: System{Code: service, Name: service, Owner: "ops", Category: "tickets", Zone: "desk", Environment: "test"}})
	if service == "oa" {
		id := command("author", Command{Action: "policyDraft", Policy: Policy{Environment: "test", Organization: "oa-corp", MaxRisk: "R2"}})["id"].(string)
		command("reviewer", Command{Action: "policyApprove", ID: id})
		command("operator", Command{Action: "policyActivate", ID: id})
	}
	data, err := os.ReadFile(dir + "octop-manifests.json")
	var manifests []Manifest
	if err != nil || json.Unmarshal(data, &manifests) != nil || len(manifests) != 2 {
		t.Fatalf("invalid %s examples", service)
	}
	for _, manifest := range manifests {
		id := command("author", Command{Action: "candidate", Manifest: manifest})["id"].(string)
		command("reviewer", Command{Action: "approve", ID: id})
		command("operator", Command{Action: "activate", ID: id})
	}
}
