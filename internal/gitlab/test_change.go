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
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jhzhfree/eac/internal/contract"
)

const (
	sourceLimit = 64 << 10
	windowSize  = 10
	maxLine     = 999990
)

var sourcePath = regexp.MustCompile(`^(src|app|lib|tests)/([A-Za-z0-9_-][A-Za-z0-9_.-]*/)*[A-Za-z0-9_-][A-Za-z0-9_.-]*\.(py|java|ts|tsx|js|jsx|go|rs|css|vue)$`)

type TestChangeConfig struct {
	EACSecretFile string   `json:"eacSecretFile"`
	TokenFile     string   `json:"tokenFile"`
	BaseBranch    string   `json:"baseBranch"`
	CISHA256      string   `json:"ciSha256"`
	Files         []string `json:"files"`
}

type testChange struct {
	base, ci, secret, token string
	files                   map[string]bool
}

func loadTestChange(cfg *TestChangeConfig, readSecret, readToken string) (*testChange, error) {
	if cfg == nil {
		return nil, nil
	}
	secret, secretErr := readKey(cfg.EACSecretFile)
	token, tokenErr := readKey(cfg.TokenFile)
	digest, digestErr := hex.DecodeString(cfg.CISHA256)
	if secretErr != nil || tokenErr != nil || len(secret) < 32 || token == secret || token == readSecret ||
		token == readToken || secret == readToken || digestErr != nil || len(digest) != sha256.Size ||
		!ValidRef(cfg.BaseBranch) || len(cfg.BaseBranch) > 128 ||
		strings.HasPrefix(cfg.BaseBranch, "qwenpaw-test/") || len(cfg.Files) == 0 {
		return nil, errConfig
	}
	files := make(map[string]bool, len(cfg.Files))
	for _, file := range cfg.Files {
		if !ValidSourcePath(file) || files[file] {
			return nil, errConfig
		}
		files[file] = true
	}
	return &testChange{base: cfg.BaseBranch, ci: hex.EncodeToString(digest), secret: secret, token: token, files: files}, nil
}

func ValidSourcePath(path string) bool { return len(path) <= 180 && sourcePath.MatchString(path) }

type repositoryCommit struct {
	ID      string
	Message string
	Parents []string `json:"parent_ids"`
}

type repositoryBranch struct {
	Name      string
	Protected bool
	Commit    repositoryCommit
}

func (a *adapter) readBranch(r *http.Request, project, token, branch string) (repositoryBranch, error) {
	var head repositoryBranch
	_, err := a.get(r.Context(), project+"/repository/branches/"+url.PathEscape(branch), token, nil, &head)
	if err == nil && (head.Name != branch || !ValidCommit(head.Commit.ID)) {
		err = errAccess
	}
	return head, err
}

type repositoryFile struct {
	Path     string `json:"file_path"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
	Commit   string `json:"commit_id"`
	Last     string `json:"last_commit_id"`
}

func (a *adapter) readRepositoryFile(r *http.Request, project, token, path, ref string) (repositoryFile, []byte, error) {
	var file repositoryFile
	_, err := a.get(r.Context(), project+"/repository/files/"+url.PathEscape(path), token, url.Values{"ref": {ref}}, &file)
	if err != nil {
		return file, nil, err
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(file.Content)
	if err != nil || len(raw) > sourceLimit || file.Path != path || file.Encoding != "base64" ||
		!ValidCommit(file.Commit) || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return file, nil, errAccess
	}
	return file, raw, nil
}

func sourceLines(raw []byte) []string {
	lines := strings.SplitAfter(string(raw), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func withoutEnding(line string) string {
	if strings.HasSuffix(line, "\n") {
		return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	}
	return line
}

func (a *adapter) testSource(r *http.Request, project, token string) (map[string]any, error) {
	rule := a.accounts[project].testChange
	query, err := queryValues(r, "path", "first")
	path := query.Get("path")
	first, firstErr := strconv.Atoi(query.Get("first"))
	if err != nil || firstErr != nil || first < 1 || first > maxLine || strconv.Itoa(first) != query.Get("first") {
		return nil, errQuery
	}
	if rule == nil || !rule.files[path] {
		return nil, errAccess
	}
	if err := a.checkTestRepository(r, project, token); err != nil {
		return nil, err
	}
	file, raw, err := a.readRepositoryFile(r, project, token, path, rule.base)
	if err != nil {
		return nil, err
	}
	if !ValidCommit(file.Last) {
		return nil, errAccess
	}
	if err := a.checkCI(r, project, token, file.Commit, rule.ci); err != nil {
		return nil, err
	}
	lines := sourceLines(raw)
	if first > len(lines) {
		return nil, errQuery
	}
	window := []map[string]any{}
	for i := first - 1; i < min(len(lines), first-1+windowSize); i++ {
		text := withoutEnding(lines[i])
		if strings.ContainsRune(text, '\r') || len(utf16.Encode([]rune(text))) > 256 {
			return nil, errQuery
		}
		window = append(window, map[string]any{"number": i + 1, "text": text})
	}
	return map[string]any{"path": path, "base_sha": file.Commit, "file_sha": file.Last, "lines": window}, nil
}

// Change is the bounded edit presented to the reviewer and used to reconcile
// a commit. Its digest can be sent on a lookup without exposing the source text.
type Change struct {
	RunID       string `json:"run_id"`
	Path        string `json:"path"`
	Base        string `json:"base_sha"`
	File        string `json:"file_sha"`
	First       int    `json:"first"`
	Line        int    `json:"line"`
	Count       int    `json:"line_count"`
	Replacement string `json:"replacement"`
}

func (c Change) Valid() bool {
	return runID.MatchString(c.RunID) && ValidSourcePath(c.Path) && ValidCommit(c.Base) && ValidCommit(c.File) &&
		c.First >= 1 && c.First <= maxLine && c.Line >= c.First && c.Line < c.First+windowSize &&
		c.Count >= 1 && c.Count <= c.First+windowSize-c.Line &&
		len(utf16.Encode([]rune(c.Replacement))) <= 256 && strings.Count(c.Replacement, "\n") < windowSize &&
		strings.IndexFunc(c.Replacement, func(ch rune) bool { return ch < 32 && ch != '\n' && ch != '\t' }) < 0
}

func (c Change) Digest() string {
	data, _ := json.Marshal(c)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (c Change) apply(raw []byte) (string, error) {
	lines := sourceLines(raw)
	start, end := c.Line-1, c.Line-1+c.Count
	if end > len(lines) {
		return "", errQuery
	}
	old := make([]string, 0, c.Count)
	for _, line := range lines[start:end] {
		old = append(old, withoutEnding(line))
	}
	if c.Replacement == strings.Join(old, "\n") {
		return "", errQuery
	}
	ending := "\n"
	if strings.HasSuffix(lines[start], "\r\n") {
		ending = "\r\n"
	}
	tail := lines[end-1][len(old[len(old)-1]):]
	return strings.Join(lines[:start], "") + strings.ReplaceAll(c.Replacement, "\n", ending) +
		tail + strings.Join(lines[end:], ""), nil
}

func changeMessage(id, digest string) string {
	return "QwenPaw test change\n\nEAC-Invocation: " + id + "\nEAC-Change-Digest: " + digest
}

func changeReceipt(c repositoryCommit, branch, base, id, digest string) (map[string]any, error) {
	if !ValidCommit(c.ID) || len(c.Parents) != 1 || c.Parents[0] != base ||
		strings.TrimRight(c.Message, "\n") != changeMessage(id, digest) {
		return nil, errUpstream
	}
	// The REST ledger uses a numeric handle. The full SHA is the commit evidence.
	handle, _ := strconv.ParseInt(c.ID[:13], 16, 64)
	return map[string]any{"requestId": id, "receiptId": handle + 1, "branch": branch, "commit": c.ID}, nil
}

func (a *adapter) commitTestChange(r *http.Request, project, token string) (map[string]any, error) {
	rule := a.accounts[project].testChange
	id := r.Header.Get("X-EAC-Request-Id")
	if rule == nil || !invocationID.MatchString(id) || r.Header.Get("Idempotency-Key") != id {
		return nil, errAccess
	}
	var patch Change
	data, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if r.URL.RawQuery != "" || err != nil || len(data) > 4096 || !utf8.Valid(data) || !contract.Unique(data, false) {
		return nil, errQuery
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&patch) != nil || !patch.Valid() {
		return nil, errQuery
	}
	if !rule.files[patch.Path] {
		return nil, errAccess
	}
	branch, digest := "qwenpaw-test/"+patch.RunID, patch.Digest()
	head, err := a.readBranch(r, project, token, branch)
	if err == nil {
		if !head.Protected {
			return nil, errAccess
		}
		receipt, err := changeReceipt(head.Commit, branch, patch.Base, id, digest)
		if err != nil {
			return nil, errAccess
		}
		return receipt, nil
	}
	if err != errMissing {
		return nil, err
	}
	if err := a.checkTestRepository(r, project, token); err != nil {
		return nil, err
	}
	file, raw, err := a.readRepositoryFile(r, project, token, patch.Path, rule.base)
	if err != nil {
		return nil, err
	}
	if file.Commit != patch.Base || file.Last != patch.File {
		return nil, errStale
	}
	if err := a.checkCI(r, project, token, patch.Base, rule.ci); err != nil {
		return nil, err
	}
	edited, err := patch.apply(raw)
	if err != nil || len(edited) > sourceLimit {
		return nil, errAccess
	}
	body, _ := json.Marshal(map[string]any{
		"branch": branch, "start_sha": patch.Base, "commit_message": changeMessage(id, digest),
		"actions": []map[string]string{{
			"action": "update", "file_path": patch.Path, "content": edited, "last_commit_id": patch.File,
		}},
	})
	var commit repositoryCommit
	if _, err := a.request(r.Context(), http.MethodPost, project+"/repository/commits", rule.token, nil, bytes.NewReader(body), &commit); err != nil {
		return nil, err
	}
	return changeReceipt(commit, branch, patch.Base, id, digest)
}

func (a *adapter) testChangeReceipt(r *http.Request, project, token string) (map[string]any, error) {
	id := r.PathValue("invocationId")
	if a.accounts[project].testChange == nil || !invocationID.MatchString(id) || r.Header.Get("X-EAC-Request-Id") != id {
		return nil, errAccess
	}
	query, err := queryValues(r, "run_id", "base_sha", "digest")
	run, base, digest := query.Get("run_id"), query.Get("base_sha"), query.Get("digest")
	decoded, decodeErr := hex.DecodeString(digest)
	if err != nil || !runID.MatchString(run) || !ValidCommit(base) || decodeErr != nil || len(decoded) != sha256.Size {
		return nil, errQuery
	}
	branch := "qwenpaw-test/" + run
	head, err := a.readBranch(r, project, token, branch)
	if err != nil {
		return nil, err
	}
	if !head.Protected {
		return nil, errAccess
	}
	return changeReceipt(head.Commit, branch, base, id, digest)
}
