package gitlab

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
)

const maxReceiptID = 9007199254740991

var (
	testBranch   = regexp.MustCompile(`^qwenpaw-test/[0-9a-f]{32}$`)
	commitSHA    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	runID        = regexp.MustCompile(`^[0-9a-f]{32}$`)
	invocationID = regexp.MustCompile(`^[0-9a-f]{48}$`)
	jobName      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,47}$`)
	artifactName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
	failureCode  = regexp.MustCompile(`^[a-z0-9_]{1,60}$`)
)

func ValidTestBranch(value string) bool { return testBranch.MatchString(value) }
func ValidCommit(value string) bool     { return commitSHA.MatchString(value) }

type TestPipelineConfig struct {
	EACSecretFile string `json:"eacSecretFile"`
	TokenFile     string `json:"tokenFile"`
	CISHA256      string `json:"ciSha256"`
	UnitJob       string `json:"unitJob"`
	DeployJob     string `json:"deployJob"`
	Environment   string `json:"environment"`
}

type testPipeline struct {
	TestPipelineConfig
	secret, token string
}

func loadTestPipeline(cfg *TestPipelineConfig, bearer, readToken string) (*testPipeline, error) {
	if cfg == nil {
		return nil, nil
	}
	token, err := readKey(cfg.TokenFile)
	secret, secretErr := readKey(cfg.EACSecretFile)
	digest, digestErr := hex.DecodeString(cfg.CISHA256)
	if err != nil || secretErr != nil || len(secret) < 32 || secret == bearer || secret == readToken ||
		token == bearer || token == secret || token == readToken || digestErr != nil || len(digest) != sha256.Size ||
		!jobName.MatchString(cfg.UnitJob) || !jobName.MatchString(cfg.DeployJob) ||
		cfg.UnitJob == cfg.DeployJob || !slices.Contains([]string{"test", "testing", "staging"}, cfg.Environment) {
		return nil, errConfig
	}
	rule := &testPipeline{TestPipelineConfig: *cfg, secret: secret, token: token}
	rule.CISHA256 = hex.EncodeToString(digest)
	return rule, nil
}

type pipeline struct {
	ID      int64  `json:"id"`
	Project int64  `json:"project_id"`
	Ref     string `json:"ref"`
	SHA     string `json:"sha"`
	Source  string `json:"source"`
	Name    string `json:"name"`
	Status  string `json:"status"`
}

func (p pipeline) matches(project, branch, commit string) bool {
	return p.ID > 0 && p.ID <= maxReceiptID && strconv.FormatInt(p.Project, 10) == project &&
		p.Source == "api" && p.Ref == branch && p.SHA == commit
}

func (p pipeline) receipt(id string) map[string]any {
	return map[string]any{"requestId": id, "receiptId": p.ID, "branch": p.Ref, "commit": p.SHA}
}

// The project, reviewed CI configuration and protected branch head must agree
// before the adapter uses the separate pipeline creation credential.
func (a *adapter) checkTestBranch(r *http.Request, project, token, branch, commit string, rule *testPipeline) error {
	var repo struct {
		ID         int64  `json:"id"`
		Archived   *bool  `json:"archived"`
		ConfigPath string `json:"ci_config_path"`
	}
	if _, err := a.get(r.Context(), project, token, nil, &repo); err != nil {
		return err
	}
	if strconv.FormatInt(repo.ID, 10) != project || repo.Archived == nil || *repo.Archived ||
		(repo.ConfigPath != "" && repo.ConfigPath != ".gitlab-ci.yml") {
		return errAccess
	}
	var ci struct {
		Path     string `json:"file_path"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Commit   string `json:"commit_id"`
	}
	if _, err := a.get(r.Context(), project+"/repository/files/.gitlab-ci.yml", token, url.Values{"ref": {commit}}, &ci); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(ci.Content)
	digest := sha256.Sum256(raw)
	if err != nil || len(raw) == 0 || len(raw) > 64<<10 || ci.Path != ".gitlab-ci.yml" ||
		ci.Encoding != "base64" || ci.Commit != commit || hex.EncodeToString(digest[:]) != rule.CISHA256 {
		return errAccess
	}
	var head struct {
		Name      string `json:"name"`
		Protected bool   `json:"protected"`
		Commit    struct{ ID string }
	}
	if _, err := a.get(r.Context(), project+"/repository/branches/"+url.PathEscape(branch), token, nil, &head); err != nil {
		return err
	}
	if head.Name != branch || !head.Protected || head.Commit.ID != commit {
		return errAccess
	}
	return nil
}

func (a *adapter) startTestPipeline(r *http.Request, project, token string) (map[string]any, error) {
	rule := a.accounts[project].testPipeline
	id := r.Header.Get("X-EAC-Request-Id")
	if rule == nil || !invocationID.MatchString(id) || r.Header.Get("Idempotency-Key") != id {
		return nil, errAccess
	}
	var args struct {
		RunID  string `json:"runId"`
		Branch string `json:"branch"`
		Commit string `json:"commit"`
	}
	body := json.NewDecoder(io.LimitReader(r.Body, 2049))
	body.DisallowUnknownFields()
	if body.Decode(&args) != nil || body.Decode(new(any)) != io.EOF ||
		!runID.MatchString(args.RunID) || !ValidTestBranch(args.Branch) || !ValidCommit(args.Commit) {
		return nil, errQuery
	}
	if err := a.checkTestBranch(r, project, token, args.Branch, args.Commit, rule); err != nil {
		return nil, err
	}
	name := "qwenpaw-" + id
	data, _ := json.Marshal(map[string]any{
		"ref": args.Branch,
		"variables": []map[string]string{
			{"key": "QWENPAW_TEST_COMMIT", "value": args.Commit},
			{"key": "QWENPAW_EAC_PIPELINE_NAME", "value": name},
		},
	})
	var p pipeline
	if _, err := a.request(r.Context(), http.MethodPost, project+"/pipeline", rule.token, nil, bytes.NewReader(data), &p); err != nil {
		return nil, err
	}
	if !p.matches(project, args.Branch, args.Commit) || p.Name != name {
		return nil, errUpstream
	}
	return p.receipt(id), nil
}

func (a *adapter) testPipelineReceipt(r *http.Request, project, token string) (map[string]any, error) {
	id := r.PathValue("invocationId")
	if a.accounts[project].testPipeline == nil || !invocationID.MatchString(id) || r.Header.Get("X-EAC-Request-Id") != id {
		return nil, errAccess
	}
	query, err := queryValues(r, "branch", "commit")
	branch, commit := query.Get("branch"), query.Get("commit")
	if err != nil || !ValidTestBranch(branch) || !ValidCommit(commit) {
		return nil, errQuery
	}
	name := "qwenpaw-" + id
	var rows []pipeline
	headers, err := a.get(r.Context(), project+"/pipelines", token, url.Values{
		"name": {name}, "source": {"api"}, "ref": {branch}, "sha": {commit}, "per_page": {"2"},
	}, &rows)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 || headers.Get("X-Next-Page") != "" || rows[0].Name != name ||
		!rows[0].matches(project, branch, commit) {
		return nil, errUpstream
	}
	return rows[0].receipt(id), nil
}

type pipelineJob struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Ref      string `json:"ref"`
	Status   string `json:"status"`
	Failure  string `json:"failure_reason"`
	Commit   struct{ ID string }
	Artifact struct {
		Filename string
	} `json:"artifacts_file"`
}

func validTestStatus(state string) bool { return ValidStatus(state) || state == "canceling" }

func (a *adapter) testPipelineStatus(r *http.Request, project, token string) (map[string]any, error) {
	rule := a.accounts[project].testPipeline
	id := r.PathValue("pipelineId")
	query, err := queryValues(r, "branch", "commit")
	branch, commit := query.Get("branch"), query.Get("commit")
	if rule == nil {
		return nil, errAccess
	}
	if err != nil || !ValidID(id) || !ValidTestBranch(branch) || !ValidCommit(commit) {
		return nil, errQuery
	}
	path := project + "/pipelines/" + id
	var p pipeline
	if _, err := a.get(r.Context(), path, token, nil, &p); err != nil {
		return nil, err
	}
	if !p.matches(project, branch, commit) || strconv.FormatInt(p.ID, 10) != id || !validTestStatus(p.Status) {
		return nil, errUpstream
	}
	var jobs []pipelineJob
	headers, err := a.get(r.Context(), path+"/jobs", token, url.Values{"per_page": {"50"}}, &jobs)
	if err != nil {
		return nil, err
	}
	if jobs == nil || len(jobs) > 50 || headers.Get("X-Next-Page") != "" {
		return nil, errUpstream
	}
	selected := map[string]pipelineJob{
		rule.UnitJob: {Status: "created"}, rule.DeployJob: {Status: "created"},
	}
	for _, job := range jobs {
		current, ok := selected[job.Name]
		if !ok || !ValidID(strconv.FormatInt(job.ID, 10)) || job.Ref != branch ||
			job.Commit.ID != commit || !validTestStatus(job.Status) {
			return nil, errUpstream
		}
		if job.ID > current.ID {
			selected[job.Name] = job
		}
	}
	unit, deploy := selected[rule.UnitJob], selected[rule.DeployJob]
	artifacts := []map[string]string{}
	reason := ""
	for _, job := range []pipelineJob{unit, deploy} {
		if artifactName.MatchString(job.Artifact.Filename) {
			artifacts = append(artifacts, map[string]string{"job_id": strconv.FormatInt(job.ID, 10), "name": job.Artifact.Filename})
		}
		if reason == "" && job.Status == "failed" && failureCode.MatchString(job.Failure) {
			reason = job.Failure
		}
	}
	if p.Status == "success" {
		confirmed, err := a.testDeployment(r, project, token, commit, rule.Environment, deploy.ID)
		if err != nil {
			return nil, err
		}
		if unit.Status != "success" || deploy.Status != "success" || !confirmed {
			p.Status, reason = "failed", "test_deployment_unconfirmed"
		}
	}
	return map[string]any{
		"branch": branch, "commit": commit, "state": p.Status, "unit_state": unit.Status,
		"deploy_state": deploy.Status, "environment": rule.Environment, "reason": reason, "artifacts": artifacts,
	}, nil
}

func (a *adapter) testDeployment(r *http.Request, project, token, commit, environment string, deployJob int64) (bool, error) {
	var deployments []struct {
		SHA         string
		Status      string
		Environment struct{ Name string }
		Deployable  struct{ ID int64 }
	}
	_, err := a.get(r.Context(), project+"/deployments", token, url.Values{
		"environment": {environment}, "status": {"success"}, "order_by": {"id"}, "sort": {"desc"}, "per_page": {"20"},
	}, &deployments)
	if err != nil || deployments == nil || len(deployments) > 20 {
		return false, errUpstream
	}
	for _, d := range deployments {
		if deployJob > 0 && d.Deployable.ID == deployJob && d.SHA == commit &&
			d.Environment.Name == environment && d.Status == "success" {
			return true, nil
		}
	}
	return false, nil
}
