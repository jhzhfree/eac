package pilot

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jhzhfree/eac/internal/gitlab"
	"github.com/jhzhfree/eac/internal/iam"
)

func registerQwenPawGitLabFixture(t *testing.T, app *App, vault map[string]string, subjects string) {
	t.Helper()
	projects := map[string]string{"101": "PLAT", "202": "FIN"}
	tokens := map[string]string{"101": iam.ID(), "202": iam.ID()}
	var mu sync.Mutex
	calls := map[string]int{}
	delivery := newGitLabDeliveryFixture(t, app, vault["plat-gitlab-test-key"], vault["plat-gitlab-change-key"], tokens["101"])
	git := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := strings.TrimPrefix(r.URL.Path, "/api/v4/projects/")
		project, operation, _ := strings.Cut(target, "/")
		if delivery != nil && project == "101" && delivery.serve(w, r, operation) {
			return
		}
		if r.Method != http.MethodGet || tokens[project] == "" || r.Header.Get("PRIVATE-TOKEN") != tokens[project] ||
			r.Header.Get("Authorization") != "" || r.Header.Get("X-EAC-Subject") != "" {
			t.Error("GitLab received a request with the wrong project account or credentials")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mu.Lock()
		calls[target]++
		mu.Unlock()
		id, _ := strconv.Atoi(project)
		query := r.URL.Query()
		const updated = "2026-10-01T08:00:00Z"
		merge := M{
			"iid": 5, "title": "Verify project " + project, "state": "opened", "updated_at": updated,
			"target_project_id": id, "source_branch": "feature/check", "target_branch": "main",
			"draft": true, "description": "private merge text",
		}
		switch {
		case operation == "" && len(query) == 0:
			write(w, 200, M{
				"id": id, "name": "Fixture " + project, "path_with_namespace": "acme/project-" + project,
				"default_branch": "main", "archived": false, "private": "private project details",
			})
		case operation == "merge_requests/5" && len(query) == 0:
			write(w, 200, merge)
		case operation == "merge_requests" && query.Get("scope") == "all" && query.Get("per_page") == "10":
			if query.Get("page") == "2" && query.Get("state") == "opened" {
				write(w, 200, []M{})
				return
			}
			if query.Get("page") == "1" && query.Get("state") == "opened" {
				w.Header().Set("X-Next-Page", "2")
				write(w, 200, []M{merge})
				return
			}
			if query.Get("page") == "1" && query.Get("state") == "merged" {
				merge["state"] = "merged"
				write(w, 200, []M{merge})
				return
			}
			t.Error("GitLab merge request pagination or filters changed")
			w.WriteHeader(http.StatusBadRequest)
		case operation == "pipelines" && query.Get("page") == "1" && query.Get("per_page") == "10" &&
			query.Get("status") == "failed" && (query.Get("ref") == "main" || query.Get("ref") == "wrong-scope"):
			if query.Get("ref") == "wrong-scope" {
				id = 303
			}
			write(w, 200, []M{{
				"id": 18, "project_id": id, "ref": query.Get("ref"), "status": "failed",
				"updated_at": updated, "variables": "private pipeline variables",
			}})
		default:
			t.Error("GitLab received an unexpected route or query")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(git.Close)

	dir := t.TempDir()
	file := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := gitlab.Config{
		Origin: git.URL, Projects: map[string]gitlab.ProjectConfig{},
		CAFile: file("gitlab-ca.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: git.Certificate().Raw})),
	}
	for id, project := range projects {
		cfg.Projects[id] = gitlab.ProjectConfig{
			EACSecretFile:   file(id+"-eac.key", []byte(vault[strings.ToLower(project)+"-gitlab-key"])),
			GitLabTokenFile: file(id+"-gitlab.key", []byte(tokens[id])),
		}
	}
	if delivery != nil {
		project := cfg.Projects["101"]
		project.TestPipeline = &gitlab.TestPipelineConfig{
			EACSecretFile: file("delivery-eac.key", []byte(delivery.secret)),
			TokenFile:     file("delivery-gitlab.key", []byte(delivery.writeToken)),
			CISHA256:      delivery.digest, UnitJob: "unit_tests", DeployJob: "deploy_test", Environment: "test",
		}
		project.TestChange = &gitlab.TestChangeConfig{
			EACSecretFile: file("change-eac.key", []byte(delivery.changeSecret)),
			TokenFile:     file("change-gitlab.key", []byte(delivery.changeToken)),
			CISHA256:      delivery.digest, BaseBranch: "main", Files: []string{"src/pricing.py"},
		}
		cfg.Projects["101"] = project
	}
	handler, err := gitlab.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	adapter := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			project := r.Header.Get("X-EAC-Project")
			data, err := os.ReadFile(subjects)
			var owners map[string]string
			if err != nil || json.Unmarshal(data, &owners) != nil || owners[projects[project]] == "" ||
				owners[projects[project]] != r.Header.Get("X-EAC-Subject") ||
				!oaID.MatchString(r.Header.Get("X-EAC-Request-Id")) ||
				(!strings.HasPrefix(r.URL.Path+"/", "/projects/"+project+"/") &&
					r.URL.Path != "/pipeline-receipts/"+r.Header.Get("X-EAC-Request-Id") &&
					r.URL.Path != "/change-receipts/"+r.Header.Get("X-EAC-Request-Id")) {
				t.Error("GitLab adapter received a request outside the granted employee and project")
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(adapter.Close)
	for _, account := range app.rest["gitlab"].members {
		account.Endpoint, account.backend.client = adapter.URL, adapter.Client()
	}
	if delivery != nil {
		for _, system := range []string{gitLabTestSystem, gitLabChangeSystem} {
			profile := app.rest[system]
			account := profile.member(profile.Account)
			account.Endpoint, account.backend.client = adapter.URL, adapter.Client()
		}
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for project := range projects {
			for _, ending := range []string{"", "/merge_requests", "/merge_requests/5", "/pipelines"} {
				if calls[project+ending] == 0 {
					t.Errorf("the scoped GitLab fixture did not receive %s%s", project, ending)
				}
			}
		}
	})
}
