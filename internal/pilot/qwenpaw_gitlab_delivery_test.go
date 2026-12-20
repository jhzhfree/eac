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
	changeSecret, changeToken             string
	ci                                    []byte
	mu                                    sync.Mutex
	created                               map[string]M
	changes                               map[string]M
	lookups, posts                        int
	changePosts, sourceReads              int
}

func newGitLabDeliveryFixture(t *testing.T, app *App, secret, changeSecret, readToken string) *gitLabDeliveryFixture {
	t.Helper()
	if secret == "" {
		return nil
	}
	ci, err := os.ReadFile("../../examples/gitlab/qwenpaw-test.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(ci)
	f := &gitLabDeliveryFixture{t: t, app: app, secret: secret, changeSecret: changeSecret, readToken: readToken,
		writeToken: iam.ID(), changeToken: iam.ID(), digest: hex.EncodeToString(hash[:]), ci: ci,
		created: map[string]M{}, changes: map[string]M{}}
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.posts != 2 || f.lookups == 0 || len(f.created) != 2 {
			t.Errorf("GitLab should create two reviewed pipelines and reconcile the lost response: %d writes, %d lookups", f.posts, f.lookups)
		}
		if f.changePosts != 1 || len(f.changes) != 1 || f.sourceReads != 5 {
			t.Errorf("GitLab should apply one change and refuse the stale and revoked changes: %d writes, %d source reads", f.changePosts, f.sourceReads)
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
	if operation == "repository/commits" {
		method, token = http.MethodPost, f.changeToken
	}
	if r.Method != method || r.Header.Get("PRIVATE-TOKEN") != token || r.Header.Get("Authorization") != "" {
		f.t.Error("GitLab test delivery used the wrong method or credential")
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	commit := strings.Repeat("c", 40)
	base := strings.Repeat("a", 40)
	switch {
	case operation == "repository/files/.gitlab-ci.yml" && (query.Get("ref") == commit || query.Get("ref") == base):
		write(w, 200, M{"file_path": ".gitlab-ci.yml", "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString(f.ci), "commit_id": query.Get("ref")})
	case operation == "repository/files/src/pricing.py" && query.Get("ref") == "main":
		f.sourceReads++
		last := strings.Repeat("b", 40)
		if f.sourceReads >= 4 {
			last = strings.Repeat("d", 40)
		}
		raw := []byte("# pricing\r\n# fixture\r\nDEFAULT_RATE = 1\r\nSURCHARGE = 0\r\n")
		write(w, 200, M{"file_path": "src/pricing.py", "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString(raw), "commit_id": base, "last_commit_id": last})
	case strings.HasPrefix(operation, "repository/branches/"):
		branch := strings.TrimPrefix(operation, "repository/branches/")
		if head := f.changes[branch]; head != nil {
			write(w, 200, M{"name": branch, "protected": true, "commit": head})
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case operation == "repository/commits":
		f.commit(w, r, base, commit)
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

func (f *gitLabDeliveryFixture) commit(w http.ResponseWriter, r *http.Request, base, commit string) {
	f.changePosts++
	var body struct {
		Branch   string
		StartSHA string `json:"start_sha"`
		Message  string `json:"commit_message"`
		Actions  []struct {
			Action  string
			Path    string `json:"file_path"`
			Content string
			Last    string `json:"last_commit_id"`
		}
	}
	if decode(r.Body, &body) != nil || !gitlab.ValidTestBranch(body.Branch) ||
		body.StartSHA != base || len(body.Actions) != 1 ||
		body.Actions[0].Action != "update" || body.Actions[0].Path != "src/pricing.py" ||
		body.Actions[0].Last != strings.Repeat("b", 40) ||
		body.Actions[0].Content != "# pricing\r\n# fixture\r\nDEFAULT_RATE = 2\r\nSURCHARGE = 1\r\n" {
		f.t.Error("GitLab received an incorrect file edit or base version")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	_, marker, found := strings.Cut(body.Message, "\n\nEAC-Invocation: ")
	id, _, _ := strings.Cut(marker, "\n")
	var reviewer string
	if !found || f.changes[body.Branch] != nil ||
		f.app.DB.QueryRow(r.Context(), "SELECT reviewer FROM calls WHERE id=$1 AND tool=$2 AND status='DISPATCHING'", id, gitLabChangeSystem+"/"+gitLabChangeCommitTool).Scan(&reviewer) != nil ||
		reviewer != "reviewer" {
		f.t.Error("GitLab commit bypassed review or repeated a write")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.changes[body.Branch] = M{"id": commit, "message": body.Message, "parent_ids": []string{base}}
	panic(http.ErrAbortHandler) // Commit accepted before the response is lost.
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
