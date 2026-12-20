// Package gitlab provides a scoped REST adapter for GitLab's project read APIs.
package gitlab

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
)

const (
	perPage    = 10
	maxPage    = 100
	maxPayload = 512 << 10
)

var (
	projectID = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	namespace = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*)+$`)
	refName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,254}$`)
	employee  = regexp.MustCompile(`^qwenpaw-employee-[0-9a-f]{32}$`)
	basePath  = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)*$`)
	keyValue  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	statuses  = []string{
		"created", "waiting_for_resource", "preparing", "pending", "running",
		"success", "failed", "canceled", "skipped", "manual", "scheduled",
	}
	errConfig   = errors.New("invalid GitLab adapter configuration")
	errAccess   = errors.New("GitLab project unavailable")
	errMissing  = errors.New("GitLab record unavailable")
	errStale    = errors.New("GitLab source version changed")
	errUpstream = errors.New("invalid GitLab response")
	errQuery    = errors.New("invalid GitLab query")
)

func ValidID(value string) bool     { return projectID.MatchString(value) }
func ValidRef(value string) bool    { return refName.MatchString(value) }
func ValidStatus(value string) bool { return slices.Contains(statuses, value) }

type ProjectConfig struct {
	EACSecretFile   string              `json:"eacSecretFile"`
	GitLabTokenFile string              `json:"gitlabTokenFile"`
	TestPipeline    *TestPipelineConfig `json:"testPipeline,omitempty"`
	TestChange      *TestChangeConfig   `json:"testChange,omitempty"`
}

type Config struct {
	Origin   string                   `json:"origin"`
	CAFile   string                   `json:"caFile,omitempty"`
	Projects map[string]ProjectConfig `json:"projects"`
}

type account struct {
	bearer, token string
	testPipeline  *testPipeline
	testChange    *testChange
}

type adapter struct {
	origin   string
	client   *http.Client
	accounts map[string]account
}

// NewHandler pins the upstream origin and loads credentials before listening.
func NewHandler(cfg Config) (http.Handler, error) {
	origin, err := url.Parse(strings.TrimRight(cfg.Origin, "/"))
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" ||
		origin.User != nil || origin.RawPath != "" ||
		strings.ContainsAny(cfg.Origin, "\\?#") ||
		!basePath.MatchString(origin.Path) || len(cfg.Projects) == 0 {
		return nil, errConfig
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		roots, err := x509.SystemCertPool()
		ca, readErr := os.ReadFile(cfg.CAFile)
		if err != nil || readErr != nil || !roots.AppendCertsFromPEM(ca) {
			return nil, errConfig
		}
		tlsConfig.RootCAs = roots
	}
	a := adapter{
		origin: origin.String(),
		client: &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig:     tlsConfig,
				MaxIdleConnsPerHost: 8,
				IdleConnTimeout:     30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		accounts: make(map[string]account, len(cfg.Projects)),
	}
	secrets := map[string]bool{}
	for id, cfg := range cfg.Projects {
		secret, err := readKey(cfg.EACSecretFile)
		token, tokenErr := readKey(cfg.GitLabTokenFile)
		if !ValidID(id) || err != nil || len(secret) < 32 || tokenErr != nil ||
			secret == token || secrets[secret] {
			return nil, errConfig
		}
		secrets[secret] = true
		rule, err := loadTestPipeline(cfg.TestPipeline, secret, token)
		if err != nil {
			return nil, err
		}
		if rule != nil {
			if secrets[rule.secret] {
				return nil, errConfig
			}
			secrets[rule.secret] = true
		}
		change, err := loadTestChange(cfg.TestChange, secret, token)
		if err != nil {
			return nil, err
		}
		if change != nil {
			if secrets[change.secret] || rule != nil &&
				(change.token == rule.token || change.secret == rule.token || change.token == rule.secret) {
				return nil, errConfig
			}
			secrets[change.secret] = true
		}
		a.accounts[id] = account{bearer: "Bearer " + secret, token: token, testPipeline: rule, testChange: change}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.health)
	mux.HandleFunc("GET /projects/{projectId}", a.scoped(http.MethodGet, projectCredential, a.project))
	mux.HandleFunc("GET /projects/{projectId}/merge-requests", a.scoped(http.MethodGet, projectCredential, a.mergeRequests))
	mux.HandleFunc("GET /projects/{projectId}/merge-requests/{iid}", a.scoped(http.MethodGet, projectCredential, a.mergeRequest))
	mux.HandleFunc("GET /projects/{projectId}/pipelines", a.scoped(http.MethodGet, projectCredential, a.pipelines))
	mux.HandleFunc("POST /projects/{projectId}/test-pipelines", a.scoped(http.MethodPost, pipelineCredential, a.startTestPipeline))
	mux.HandleFunc("GET /projects/{projectId}/test-pipelines/{pipelineId}", a.scoped(http.MethodGet, pipelineCredential, a.testPipelineStatus))
	mux.HandleFunc("GET /pipeline-receipts/{invocationId}", a.scoped(http.MethodGet, pipelineCredential, a.testPipelineReceipt))
	mux.HandleFunc("GET /projects/{projectId}/test-source", a.scoped(http.MethodGet, changeCredential, a.testSource))
	mux.HandleFunc("POST /projects/{projectId}/test-changes", a.scoped(http.MethodPost, changeCredential, a.commitTestChange))
	mux.HandleFunc("GET /change-receipts/{invocationId}", a.scoped(http.MethodGet, changeCredential, a.testChangeReceipt))
	return mux, nil
}

func readKey(path string) (string, error) {
	data, err := os.ReadFile(path)
	key := strings.TrimSpace(string(data))
	if err != nil || len(key) > 4096 || !keyValue.MatchString(key) {
		return "", errConfig
	}
	return key, nil
}

func authorized(r *http.Request, bearer string) bool {
	return bearer != "" && subtle.ConstantTimeCompare(
		[]byte(r.Header.Get("Authorization")), []byte(bearer),
	) == 1
}

func (a *adapter) health(w http.ResponseWriter, r *http.Request) {
	for _, account := range a.accounts {
		if authorized(r, account.bearer) ||
			account.testPipeline != nil && authorized(r, "Bearer "+account.testPipeline.secret) ||
			account.testChange != nil && authorized(r, "Bearer "+account.testChange.secret) {
			writeJSON(w, map[string]any{"status": "ok"})
			return
		}
	}
	w.WriteHeader(http.StatusForbidden)
}

type readAction func(*http.Request, string, string) (map[string]any, error)

type credentialScope int

const (
	projectCredential credentialScope = iota
	pipelineCredential
	changeCredential
)

func (c account) credential(scope credentialScope) string {
	switch scope {
	case projectCredential:
		return c.bearer
	case pipelineCredential:
		if c.testPipeline != nil {
			return "Bearer " + c.testPipeline.secret
		}
	case changeCredential:
		if c.testChange != nil {
			return "Bearer " + c.testChange.secret
		}
	}
	return ""
}

func (a *adapter) scoped(method string, scope credentialScope, action readAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		project := r.PathValue("projectId")
		if r.PathValue("invocationId") != "" {
			project = r.Header.Get("X-EAC-Project")
		}
		subject := r.Header.Get("X-EAC-Subject")
		account := a.accounts[project]
		if !authorized(r, account.credential(scope)) || r.Header.Get("X-EAC-Project") != project ||
			!employee.MatchString(subject) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		payload, err := action(r, project, account.token)
		switch err {
		case nil:
			payload["subject"], payload["project"] = subject, project
			writeJSON(w, payload)
		case errAccess, errMissing:
			w.WriteHeader(http.StatusForbidden)
		case errQuery:
			w.WriteHeader(http.StatusBadRequest)
		case errStale:
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}
}

func writeJSON(w http.ResponseWriter, value map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(value)
}

func (a *adapter) get(ctx context.Context, path, token string, query url.Values, data any) (http.Header, error) {
	return a.request(ctx, http.MethodGet, path, token, query, nil, data)
}

func (a *adapter) request(ctx context.Context, method, path, token string, query url.Values, body io.Reader, data any) (http.Header, error) {
	target := a.origin + "/api/v4/projects/" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, errUpstream
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("PRIVATE-TOKEN", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := a.client.Do(req)
	if err != nil {
		return nil, errUpstream
	}
	defer response.Body.Close()
	expected := http.StatusOK
	if method == http.MethodPost {
		expected = http.StatusCreated
	}
	if response.StatusCode == http.StatusNotFound {
		return nil, errMissing
	}
	if response.StatusCode == http.StatusForbidden {
		return nil, errAccess
	}
	if response.StatusCode != expected {
		return nil, errUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxPayload+1))
	if err != nil || len(raw) > maxPayload || !contract.Unique(raw, false) || json.Unmarshal(raw, data) != nil {
		return nil, errUpstream
	}
	return response.Header, nil
}

func queryValues(r *http.Request, allowed ...string) (url.Values, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errQuery
	}
	for key, items := range values {
		if !slices.Contains(allowed, key) || len(items) != 1 || items[0] == "" {
			return nil, errQuery
		}
	}
	return values, nil
}

func (a *adapter) project(r *http.Request, project, token string) (map[string]any, error) {
	if _, err := queryValues(r); err != nil {
		return nil, err
	}
	var data struct {
		ID            int64  `json:"id"`
		Path          string `json:"path_with_namespace"`
		Name          string `json:"name"`
		DefaultBranch string `json:"default_branch"`
		Archived      *bool  `json:"archived"`
	}
	if _, err := a.get(r.Context(), project, token, nil, &data); err != nil {
		return nil, err
	}
	if strconv.FormatInt(data.ID, 10) != project || !namespace.MatchString(data.Path) ||
		len([]rune(data.Path)) > 256 || !validText(data.Name, 256) ||
		len([]rune(data.DefaultBranch)) > 255 || data.Archived == nil {
		return nil, errUpstream
	}
	return map[string]any{
		"path": data.Path, "name": data.Name,
		"default_branch": data.DefaultBranch, "archived": *data.Archived,
	}, nil
}

type mergeRequest struct {
	TargetProject int64  `json:"target_project_id"`
	IID           int64  `json:"iid"`
	Title         string `json:"title"`
	State         string `json:"state"`
	UpdatedAt     string `json:"updated_at"`
	SourceBranch  string `json:"source_branch"`
	TargetBranch  string `json:"target_branch"`
	Draft         *bool  `json:"draft"`
	LegacyDraft   *bool  `json:"work_in_progress"`
}

func validText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len([]rune(value)) <= limit
}

func validTime(value string) bool {
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

func (m mergeRequest) fields(project string) (map[string]any, error) {
	iid := strconv.FormatInt(m.IID, 10)
	if strconv.FormatInt(m.TargetProject, 10) != project || !ValidID(iid) ||
		!validText(m.Title, 256) || !validTime(m.UpdatedAt) ||
		!slices.Contains([]string{"opened", "closed", "merged", "locked"}, m.State) {
		return nil, errUpstream
	}
	return map[string]any{"iid": iid, "title": m.Title, "state": m.State, "updated_at": m.UpdatedAt}, nil
}

func (a *adapter) mergeRequest(r *http.Request, project, token string) (map[string]any, error) {
	iid := r.PathValue("iid")
	if _, err := queryValues(r); err != nil || !ValidID(iid) {
		return nil, errQuery
	}
	var data mergeRequest
	if _, err := a.get(r.Context(), project+"/merge_requests/"+iid, token, nil, &data); err != nil {
		return nil, err
	}
	row, err := data.fields(project)
	if data.Draft == nil {
		data.Draft = data.LegacyDraft
	}
	if err != nil || row["iid"] != iid || data.Draft == nil ||
		!validText(data.SourceBranch, 255) || !validText(data.TargetBranch, 255) {
		return nil, errUpstream
	}
	row["source_branch"], row["target_branch"], row["draft"] = data.SourceBranch, data.TargetBranch, *data.Draft
	return row, nil
}

func pagination(query url.Values, order string) (int, error) {
	page := 1
	if text := query.Get("page"); text != "" {
		number, err := strconv.Atoi(text)
		if err != nil || number < 1 || number > maxPage || strconv.Itoa(number) != text {
			return 0, errQuery
		}
		page = number
	}
	query.Set("page", strconv.Itoa(page))
	query.Set("per_page", strconv.Itoa(perPage))
	query.Set("sort", "desc")
	query.Set("order_by", order)
	return page, nil
}

func hasMore(headers http.Header, page, count int) (bool, error) {
	if values := headers.Values("X-Next-Page"); len(values) != 0 {
		if len(values) != 1 || values[0] != "" && (values[0] != strconv.Itoa(page+1) || count == 0) {
			return false, errUpstream
		}
		return page < maxPage && values[0] != "", nil
	}
	return page < maxPage && count == perPage, nil
}

func (a *adapter) mergeRequests(r *http.Request, project, token string) (map[string]any, error) {
	query, err := queryValues(r, "page", "state")
	if err != nil {
		return nil, err
	}
	page, err := pagination(query, "updated_at")
	state := query.Get("state")
	if state == "" {
		state = "opened"
	}
	if err != nil || !slices.Contains([]string{"opened", "closed", "merged", "all"}, state) {
		return nil, errQuery
	}
	query.Set("state", state)
	query.Set("scope", "all")
	var data []mergeRequest
	headers, err := a.get(r.Context(), project+"/merge_requests", token, query, &data)
	if err != nil {
		return nil, err
	}
	if data == nil || len(data) > perPage {
		return nil, errUpstream
	}
	rows, seen := make([]map[string]any, 0, len(data)), map[int64]bool{}
	for _, item := range data {
		row, err := item.fields(project)
		if err != nil || seen[item.IID] || state != "all" && item.State != state {
			return nil, errUpstream
		}
		seen[item.IID] = true
		rows = append(rows, row)
	}
	more, err := hasMore(headers, page, len(rows))
	return map[string]any{"page": page, "merge_requests": rows, "has_more": more}, err
}

func (a *adapter) pipelines(r *http.Request, project, token string) (map[string]any, error) {
	query, err := queryValues(r, "page", "status", "ref")
	if err != nil {
		return nil, err
	}
	page, err := pagination(query, "id")
	status, ref := query.Get("status"), query.Get("ref")
	if err != nil || (status != "" && !ValidStatus(status)) || (ref != "" && !ValidRef(ref)) {
		return nil, errQuery
	}
	var data []struct {
		ID        int64  `json:"id"`
		ProjectID int64  `json:"project_id"`
		Ref       string `json:"ref"`
		Status    string `json:"status"`
		UpdatedAt string `json:"updated_at"`
	}
	headers, err := a.get(r.Context(), project+"/pipelines", token, query, &data)
	if err != nil {
		return nil, err
	}
	if data == nil || len(data) > perPage {
		return nil, errUpstream
	}
	rows, seen := make([]map[string]any, 0, len(data)), map[int64]bool{}
	for _, item := range data {
		id := strconv.FormatInt(item.ID, 10)
		if strconv.FormatInt(item.ProjectID, 10) != project || !ValidID(id) || seen[item.ID] ||
			!validText(item.Ref, 255) || !ValidStatus(item.Status) || !validTime(item.UpdatedAt) ||
			(status != "" && item.Status != status) || (ref != "" && item.Ref != ref) {
			return nil, errUpstream
		}
		seen[item.ID] = true
		rows = append(rows, map[string]any{"id": id, "ref": item.Ref, "status": item.Status, "updated_at": item.UpdatedAt})
	}
	more, err := hasMore(headers, page, len(rows))
	return map[string]any{"page": page, "pipelines": rows, "has_more": more}, err
}
