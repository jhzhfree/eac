package pilot

import (
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/jira"
)

func TestJiraAdapterRejectsUnscopedReads(t *testing.T) {
	vault := map[string]string{"plat-key": iam.ID(), "fin-key": iam.ID()}
	handler := newQwenPawJiraFixture(t, vault)
	for _, tc := range []struct {
		query, project, credential string
		status                     int
	}{
		{"projectKey=FIN&startAt=0", "FIN", vault["plat-key"], http.StatusForbidden},
		{"projectKey=FIN&startAt=0", "PLAT", vault["fin-key"], http.StatusForbidden},
		{"projectKey=PLAT&issue=FIN-42", "PLAT", vault["plat-key"], http.StatusForbidden},
		{"projectKey=PLAT&startAt=0&startAt=10", "PLAT", vault["plat-key"], http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodGet, "/issues?"+tc.query, nil)
		req.Header.Set("Authorization", "Bearer "+tc.credential)
		req.Header.Set("X-EAC-Project", tc.project)
		req.Header.Set("X-EAC-Subject", "qwenpaw-employee-"+strings.Repeat("a", 32))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("query %s: status %d, want %d", tc.query, rec.Code, tc.status)
		}
	}
}

func newQwenPawJiraFixture(t *testing.T, vault map[string]string) http.Handler {
	t.Helper()
	tokens := map[string]string{"PLAT": iam.ID(), "FIN": iam.ID()}
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := ""
		for key, token := range tokens {
			if bearer(r) == token {
				project = key
				break
			}
		}
		query := r.URL.Query()
		if project == "" || r.Method != http.MethodGet || query.Get("fields") != "project,summary,status,issuetype" ||
			r.Header.Get("X-EAC-Subject") != "" || r.Header.Get("X-EAC-Project") != "" {
			t.Error("Jira received invalid upstream credentials, fields or scope headers")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		row := func(number int, upstreamProject string) M {
			return M{"key": project + "-" + strconv.Itoa(number), "fields": M{
				"project": M{"key": upstreamProject}, "summary": project + " fixture issue",
				"status": M{"name": "Open"}, "issuetype": M{"name": "Task"}, "description": "private description",
			}}
		}
		switch r.URL.Path {
		case "/tracker/rest/api/2/issue/" + project + "-42":
			write(w, 200, row(42, project))
		case "/tracker/rest/api/2/search":
			jql := query.Get("jql")
			base := fmt.Sprintf(`project = "%s"`, project)
			const order = " ORDER BY updated DESC, key ASC"
			start, err := strconv.Atoi(query.Get("startAt"))
			if err != nil {
				t.Error("Jira received a nonnumeric offset")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if query.Get("maxResults") == "11" && jql == base+order && start == 0 {
				write(w, 200, M{"issues": []M{row(42, project)}, "total": 1, "startAt": 0})
				return
			}
			const window30 = ` AND updated >= "-30d"`
			const window90 = ` AND updated >= "-90d"`
			const window7 = ` AND updated >= "-7d"`
			if query.Get("maxResults") != "10" {
				t.Error("Jira received an unbounded page request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rows := []M{}
			total := 12
			switch {
			case jql == base+window30+order && (start == 0 || start == 10 || start == 20):
				for i := start; i < min(start+10, total); i++ {
					rows = append(rows, row(42+i, project))
				}
			case jql == base+window7+order && start == 0:
				rows, total = []M{row(42, project)}, 1
			case jql == base+window90+order && start == 0:
				rows, total = []M{row(42, project), row(43, project)}, 2
			case jql == base+order && start == jira.MaxOffset:
				total = 1100
				for i := 0; i < 10; i++ {
					rows = append(rows, row(1000+i, project))
				}
			case jql == base+window90+order && project == "PLAT" && start == 50:
				rows, total = []M{row(42, "FIN")}, 51
			case jql == base+window90+order && project == "PLAT" && start == 60:
				rows, total = []M{row(42, project), row(42, project)}, 62
			default:
				t.Errorf("Jira received an unexpected project filter or pagination request: %q", jql)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			write(w, 200, M{"issues": rows, "total": total, "startAt": start})
		default:
			t.Error("Jira received an unexpected API path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	dir := t.TempDir()
	store := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := jira.Config{
		Origin:   api.URL + "/tracker",
		CAFile:   store("jira-ca.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})),
		Projects: map[string]jira.ProjectConfig{},
	}
	for project, token := range tokens {
		cfg.Projects[project] = jira.ProjectConfig{
			EACSecretFile: store(project+"-eac.key", []byte(vault[strings.ToLower(project)+"-key"])),
			JiraTokenFile: store(project+"-jira.key", []byte(token)),
		}
	}
	handler, err := jira.NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}
