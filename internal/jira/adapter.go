// Package jira adapts Jira Data Center's issue APIs to EAC's scoped REST contract.
package jira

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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jhzhfree/eac/internal/contract"
)

const (
	PageSize    = 10
	MaxOffset   = 990
	maxResponse = 128 << 10
	issueFields = "project,summary,status,issuetype"
)

var (
	projectKey  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)
	issueKey    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}-[1-9][0-9]{0,17}$`)
	employee    = regexp.MustCompile(`^(qwenpaw-employee-[0-9a-f]{32}|octop-employee-[1-9][0-9]{0,18})$`)
	contextPath = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)*$`)
	keyValue    = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)

	errConfig   = errors.New("invalid Jira adapter configuration")
	errRequest  = errors.New("invalid Jira adapter request")
	errAccess   = errors.New("Jira project unavailable")
	errUpstream = errors.New("invalid Jira response")
)

func ValidProject(project string) bool { return projectKey.MatchString(project) }

func IssueInProject(issue, project string) bool {
	return issueKey.MatchString(issue) && strings.HasPrefix(issue, project+"-")
}

func ValidWindow(days int) bool { return days == 7 || days == 30 || days == 90 }

type ProjectConfig struct {
	EACSecretFile string `json:"eacSecretFile"`
	JiraTokenFile string `json:"jiraTokenFile"`
}

type Config struct {
	Origin   string                   `json:"origin"`
	CAFile   string                   `json:"caFile,omitempty"`
	Projects map[string]ProjectConfig `json:"projects"`
}

type account struct{ bearer, token string }

type adapter struct {
	origin   string
	client   *http.Client
	accounts map[string]account
}

// NewHandler loads project credentials and pins a single HTTPS Jira origin.
func NewHandler(cfg Config) (http.Handler, error) {
	origin, err := url.Parse(strings.TrimRight(cfg.Origin, "/"))
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.Port() == "0" ||
		origin.User != nil || origin.RawPath != "" || strings.ContainsAny(cfg.Origin, "\\?#") ||
		!contextPath.MatchString(origin.Path) || len(cfg.Projects) == 0 {
		return nil, errConfig
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		roots, err := x509.SystemCertPool()
		data, readErr := os.ReadFile(cfg.CAFile)
		if err != nil || readErr != nil || !roots.AppendCertsFromPEM(data) {
			return nil, errConfig
		}
		tlsConfig.RootCAs = roots
	}
	a := adapter{
		origin: origin.String(),
		client: &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: tlsConfig, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		accounts: make(map[string]account, len(cfg.Projects)),
	}
	secrets := map[string]bool{}
	tokens := map[string]bool{}
	for project, cfg := range cfg.Projects {
		secret, secretErr := readKey(cfg.EACSecretFile)
		token, tokenErr := readKey(cfg.JiraTokenFile)
		if !ValidProject(project) || secretErr != nil || tokenErr != nil || len(secret) < 32 ||
			secrets[secret] || tokens[secret] || secrets[token] || secret == token {
			return nil, errConfig
		}
		secrets[secret] = true
		tokens[token] = true
		a.accounts[project] = account{bearer: "Bearer " + secret, token: token}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.health)
	mux.HandleFunc("GET /issues", a.issues)
	return mux, nil
}

func readKey(path string) (string, error) {
	data, err := os.ReadFile(path)
	value := strings.TrimSpace(string(data))
	if err != nil || len(value) > 4096 || !keyValue.MatchString(value) {
		return "", errConfig
	}
	return value, nil
}

func (a account) authorized(r *http.Request) bool {
	return a.bearer != "" && subtle.ConstantTimeCompare(
		[]byte(r.Header.Get("Authorization")), []byte(a.bearer),
	) == 1
}

func (a *adapter) health(w http.ResponseWriter, r *http.Request) {
	for _, account := range a.accounts {
		if account.authorized(r) {
			writeJSON(w, map[string]string{"status": "ok"})
			return
		}
	}
	w.WriteHeader(http.StatusForbidden)
}

type issue struct {
	Subject string `json:"subject"`
	Project string `json:"project"`
	Key     string `json:"issue_key"`
	Summary string `json:"summary"`
	Status  string `json:"status"`
	Type    string `json:"issue_type"`
}

type jiraIssue struct {
	Key    string
	Fields struct {
		Project   struct{ Key string }
		Summary   string
		Status    struct{ Name string }
		IssueType struct{ Name string }
	}
}

func (i jiraIssue) project(project, subject string) (issue, bool) {
	if i.Fields.Project.Key != project || !IssueInProject(i.Key, project) ||
		!validText(i.Fields.Summary, 256) || !validText(i.Fields.Status.Name, 120) ||
		!validText(i.Fields.IssueType.Name, 120) {
		return issue{}, false
	}
	return issue{subject, project, i.Key, i.Fields.Summary, i.Fields.Status.Name, i.Fields.IssueType.Name}, true
}

func validText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= limit
}

type page struct {
	Subject string  `json:"subject"`
	Project string  `json:"project"`
	Items   []issue `json:"items"`
	Start   int     `json:"start_at"`
	More    bool    `json:"has_more"`
}

func (a *adapter) issues(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	query, err := parseQuery(r.URL.RawQuery)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	project, subject := query.Get("projectKey"), r.Header.Get("X-EAC-Subject")
	account := a.accounts[project]
	if !account.authorized(r) || r.Header.Get("X-EAC-Project") != project || !employee.MatchString(subject) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var result page
	if key := query.Get("issue"); key != "" {
		if !IssueInProject(key, project) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		result, err = a.lookup(r.Context(), project, subject, account.token, key)
	} else {
		result, err = a.search(r.Context(), project, subject, account.token, query)
	}
	switch err {
	case nil:
		writeJSON(w, result)
	case errAccess:
		w.WriteHeader(http.StatusForbidden)
	case errRequest:
		w.WriteHeader(http.StatusBadRequest)
	default:
		w.WriteHeader(http.StatusBadGateway)
	}
}

func parseQuery(raw string) (url.Values, error) {
	query, err := url.ParseQuery(raw)
	if err != nil || len(query) > 3 {
		return nil, errRequest
	}
	for key, items := range query {
		switch key {
		case "projectKey", "issue", "startAt", "updatedWithinDays":
		default:
			return nil, errRequest
		}
		if len(items) != 1 || items[0] == "" {
			return nil, errRequest
		}
	}
	if query.Has("issue") && (query.Has("startAt") || query.Has("updatedWithinDays")) {
		return nil, errRequest
	}
	return query, nil
}

func (a *adapter) lookup(ctx context.Context, project, subject, token, key string) (page, error) {
	var raw jiraIssue
	if err := a.get(ctx, "issue/"+key, token, url.Values{"fields": {issueFields}}, &raw); err != nil {
		return page{}, err
	}
	row, ok := raw.project(project, subject)
	if !ok || row.Key != key {
		return page{}, errUpstream
	}
	return page{Subject: subject, Project: project, Items: []issue{row}}, nil
}

func (a *adapter) search(ctx context.Context, project, subject, token string, query url.Values) (page, error) {
	start, limit := 0, PageSize
	jql := `project = "` + project + `"`
	if text := query.Get("startAt"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 0 || n > MaxOffset || strconv.Itoa(n) != text {
			return page{}, errRequest
		}
		start = n
	}
	if window := query.Get("updatedWithinDays"); window != "" {
		n, err := strconv.Atoi(window)
		if err != nil || !ValidWindow(n) || strconv.Itoa(n) != window {
			return page{}, errRequest
		}
		jql += ` AND updated >= "-` + window + `d"`
	}
	if !query.Has("startAt") && !query.Has("updatedWithinDays") {
		// The existing recent-list route derives has_more from one extra record.
		limit++
	}
	params := url.Values{
		"jql": {jql + " ORDER BY updated DESC, key ASC"}, "fields": {issueFields},
		"startAt": {strconv.Itoa(start)}, "maxResults": {strconv.Itoa(limit)},
	}
	var raw struct {
		StartAt *int
		Total   *int
		Issues  []jiraIssue
	}
	if err := a.get(ctx, "search", token, params, &raw); err != nil {
		return page{}, err
	}
	count := len(raw.Issues)
	if raw.StartAt == nil || *raw.StartAt != start || raw.Total == nil || *raw.Total < 0 ||
		raw.Issues == nil || count > limit || (count > 0 && *raw.Total < start+count) {
		return page{}, errUpstream
	}
	items := make([]issue, 0, count)
	seen := make(map[string]bool, count)
	for _, value := range raw.Issues {
		row, ok := value.project(project, subject)
		if !ok || seen[row.Key] {
			return page{}, errUpstream
		}
		items = append(items, row)
		seen[row.Key] = true
	}
	next := start + count
	return page{
		Subject: subject, Project: project, Items: items, Start: start,
		More: count > 0 && next <= MaxOffset && next < *raw.Total,
	}, nil
}

func (a *adapter) get(ctx context.Context, path, token string, query url.Values, data any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.origin+"/rest/api/2/"+path+"?"+query.Encode(), nil)
	if err != nil {
		return errUpstream
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := a.client.Do(req)
	if err != nil {
		return errUpstream
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound {
		return errAccess
	}
	if response.StatusCode != http.StatusOK {
		return errUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || !contract.Unique(raw, false) || json.Unmarshal(raw, data) != nil {
		return errUpstream
	}
	return nil
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(value)
}
