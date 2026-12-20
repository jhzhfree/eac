package pilot

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jhzhfree/eac/internal/gitlab"
	"github.com/jhzhfree/eac/internal/iam"
)

type gitLabDeliveryFixture struct {
	t                                     *testing.T
	app                                   *App
	secret, readToken, writeToken, digest string
	ci                                    []byte
	mu                                    sync.Mutex
	created                               map[string]M
	lookups, posts                        int
}

func newGitLabDeliveryFixture(t *testing.T, app *App, secret, readToken string) *gitLabDeliveryFixture {
	t.Helper()
	if secret == "" {
		return nil
	}
	ci, err := os.ReadFile("../../examples/gitlab/qwenpaw-test.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(ci)
	f := &gitLabDeliveryFixture{t: t, app: app, secret: secret, readToken: readToken,
		writeToken: iam.ID(), digest: hex.EncodeToString(hash[:]), ci: ci, created: map[string]M{}}
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.posts != 2 || f.lookups == 0 || len(f.created) != 2 {
			t.Errorf("GitLab should create two reviewed pipelines and reconcile the lost response: %d writes, %d lookups", f.posts, f.lookups)
		}
	})
	return f
}

func (f *gitLabDeliveryFixture) serve(w http.ResponseWriter, r *http.Request, operation string) bool {
	query := r.URL.Query()
	if operation != "pipeline" && operation != "deployments" && !strings.HasPrefix(operation, "repository/") &&
		!strings.HasPrefix(operation, "pipelines/") && !(operation == "pipelines" && query.Get("name") != "") {
		return false
	}
	method, token := http.MethodGet, f.readToken
	if operation == "pipeline" {
		method, token = http.MethodPost, f.writeToken
	}
	if r.Method != method || r.Header.Get("PRIVATE-TOKEN") != token || r.Header.Get("Authorization") != "" {
		f.t.Error("GitLab test delivery used the wrong method or credential")
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	commit := strings.Repeat("c", 40)
	switch {
	case operation == "repository/files/.gitlab-ci.yml" && query.Get("ref") == commit:
		write(w, 200, M{"file_path": ".gitlab-ci.yml", "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString(f.ci), "commit_id": commit})
	case strings.HasPrefix(operation, "repository/branches/"):
		branch := strings.TrimPrefix(operation, "repository/branches/")
		write(w, 200, M{"name": branch, "protected": gitlab.ValidTestBranch(branch), "commit": M{"id": commit}})
	case operation == "pipeline":
		f.create(w, r, commit)
	case operation == "pipelines" && query.Get("name") != "":
		f.lookups++
		rows := []M{}
		if row := f.created[query.Get("name")]; row != nil && row["ref"] == query.Get("ref") &&
			row["sha"] == query.Get("sha") && query.Get("source") == "api" {
			rows = append(rows, row)
		}
		write(w, 200, rows)
	case operation == "deployments":
		write(w, 200, []M{{"sha": commit, "status": "success", "environment": M{"name": "test"}, "deployable": M{"id": 89}}})
	case strings.HasPrefix(operation, "pipelines/"):
		id, subpath, _ := strings.Cut(strings.TrimPrefix(operation, "pipelines/"), "/")
		for _, row := range f.created {
			if strconv.Itoa(row["id"].(int)) != id {
				continue
			}
			if subpath == "" {
				write(w, 200, row)
				return true
			}
			if subpath == "jobs" {
				unit := M{"id": 88, "ref": row["ref"], "commit": M{"id": commit}, "name": "unit_tests",
					"status": row["status"], "artifacts_file": M{"filename": "reports.zip"}}
				if row["status"] == "failed" {
					unit["failure_reason"] = "script_failure"
					write(w, 200, []M{unit})
				} else {
					write(w, 200, []M{unit,
						{"id": 89, "ref": row["ref"], "commit": M{"id": commit}, "name": "deploy_test", "status": "success"},
					})
				}
				return true
			}
		}
		f.t.Error("unexpected test pipeline lookup")
		w.WriteHeader(http.StatusNotFound)
	default:
		f.t.Error("unexpected GitLab test delivery route or ref")
		w.WriteHeader(http.StatusBadRequest)
	}
	return true
}

func (f *gitLabDeliveryFixture) create(w http.ResponseWriter, r *http.Request, commit string) {
	f.posts++
	var body struct {
		Ref       string
		Variables []struct{ Key, Value string }
	}
	if decode(r.Body, &body) != nil || !gitlab.ValidTestBranch(body.Ref) || len(body.Variables) != 2 ||
		body.Variables[0].Key != "QWENPAW_TEST_COMMIT" || body.Variables[0].Value != commit ||
		body.Variables[1].Key != "QWENPAW_EAC_PIPELINE_NAME" {
		f.t.Error("GitLab received an unapproved branch or CI variable")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	name := body.Variables[1].Value
	id := strings.TrimPrefix(name, "qwenpaw-")
	var reviewer string
	if f.created[name] != nil ||
		f.app.DB.QueryRow(r.Context(), "SELECT reviewer FROM calls WHERE id=$1 AND tool=$2 AND status='DISPATCHING'", id, gitLabTestSystem+"/"+gitLabTestStartTool).Scan(&reviewer) != nil ||
		reviewer != "reviewer" {
		f.t.Error("GitLab pipeline bypassed review or re-sent an unknown write")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	row := M{"id": 299 + f.posts, "project_id": 101, "source": "api",
		"name": name, "ref": body.Ref, "sha": commit, "status": "success"}
	f.created[name] = row
	if f.posts == 1 {
		panic(http.ErrAbortHandler)
	}
	row["status"] = "failed"
	write(w, 201, row)
}
