package pilot

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/gitlab"
)

const (
	gitLabChangeSystem       = "gitlab-change"
	gitLabChangeSourceTool   = "read_gitlab_delivery_source"
	gitLabChangeCommitTool   = "commit_gitlab_test_change"
	gitLabChangeApprovalTool = "get_gitlab_change_approval"
)

var gitLabSourceInputs = map[string]contract.Field{
	"asset_id": {Type: "string", In: "path", Target: "projectId", Required: true},
	"path":     {Type: "string", In: "query", Target: "path", Required: true},
	"first":    {Type: "integer", In: "query", Target: "first", Required: true},
}

var gitLabChangeInputs = map[string]contract.Field{
	"asset_id":    {Type: "string", In: "path", Target: "projectId", Required: true},
	"run_id":      {Type: "string", In: "body", Target: "run_id", Required: true},
	"path":        {Type: "string", In: "body", Target: "path", Required: true},
	"base_sha":    {Type: "string", In: "body", Target: "base_sha", Required: true},
	"file_sha":    {Type: "string", In: "body", Target: "file_sha", Required: true},
	"first":       {Type: "integer", In: "body", Target: "first", Required: true},
	"line":        {Type: "integer", In: "body", Target: "line", Required: true},
	"line_count":  {Type: "integer", In: "body", Target: "line_count", Required: true},
	"replacement": {Type: "string", In: "body", Target: "replacement", Required: true},
}

func isGitLabTestSource(r Release) bool {
	return r.key() == gitLabChangeSystem+"/"+gitLabChangeSourceTool && r.System == gitLabChangeSystem && r.Operation == "list" &&
		r.Contract != nil && r.Contract.Method == http.MethodGet && r.Contract.Path == gitLabProjectPath+"/test-source" &&
		!r.Contract.Many && maps.Equal(r.Contract.Inputs, gitLabSourceInputs)
}

func isGitLabTestChange(r Release) bool {
	return r.key() == gitLabChangeSystem+"/"+gitLabChangeCommitTool && r.System == gitLabChangeSystem && r.Operation == "submit" &&
		r.Contract != nil && r.Contract.Method == http.MethodPost && r.Contract.Path == gitLabProjectPath+"/test-changes" &&
		maps.Equal(r.Contract.Inputs, gitLabChangeInputs)
}

func gitLabChangeInput(args M) (gitlab.Change, bool) {
	var change gitlab.Change
	raw, err := json.Marshal(args)
	if err != nil || json.Unmarshal(raw, &change) != nil {
		return gitlab.Change{}, false
	}
	return change, change.Valid()
}

func (a *App) callGitLabChange(w http.ResponseWriter, req *http.Request, s State, p Identity, tool string, raw json.RawMessage) M {
	fail := a.gitLabToolFailure(w, req, p)
	if p.QwenPawDeliveryRun == "" || !p.QwenPawProof || p.QwenPawSource != (tool == gitLabChangeSourceTool) {
		return fail("ASSET_UNAVAILABLE")
	}
	if p.QwenPawObserve && tool != gitLabChangeApprovalTool {
		return fail("ASSET_UNAVAILABLE")
	}
	var name string
	switch tool {
	case gitLabChangeSourceTool:
		name = gitLabChangeSourceTool
	case gitLabChangeCommitTool, gitLabChangeApprovalTool:
		name = gitLabChangeCommitTool
	default:
		return fail("ASSET_UNAVAILABLE")
	}
	r, gid, grant, ok := s.permit(p.ID, gitLabChangeSystem+"/"+name, "invoke", "", time.Now().Unix())
	if !ok || !a.current(&s, r) || a.project(s, r, grant.Account) != p.QwenPawProject ||
		(p.QwenPawSource && !isGitLabTestSource(r)) || (!p.QwenPawSource && !isGitLabTestChange(r)) {
		return fail("ASSET_UNAVAILABLE")
	}
	in, err := r.parseInput(raw)
	if err != nil || in.Key != "" {
		return fail("INVALID_ARGUMENT")
	}
	if in.args["asset_id"] != p.QwenPawProject {
		return fail("ASSET_UNAVAILABLE")
	}
	ctx := req.Context()
	var out Result
	if p.QwenPawSource {
		path, _ := in.args["path"].(string)
		if !gitlab.ValidSourcePath(path) || !r.accepts(in) {
			return fail("INVALID_ARGUMENT")
		}
		out, err = a.callSnapshot(ctx, s, p, r.key(), in)
		if err != nil {
			return fail(gitLabDeliveryCode(err))
		}
		w.Header().Set("X-Trace-Id", out.ID)
		if out.Status != "SUCCESS" || out.Records == nil || len(*out.Records) != 1 {
			return fail("UPSTREAM_UNAVAILABLE")
		}
		data := (*out.Records)[0]
		data["asset_id"] = p.QwenPawProject
		return employeeToolResult(data)
	}
	change, valid := gitLabChangeInput(in.args)
	if !valid {
		return fail("INVALID_ARGUMENT")
	}
	if change.RunID != p.QwenPawDeliveryRun {
		return fail("ASSET_UNAVAILABLE")
	}
	in.Key = change.RunID
	if !r.accepts(in) {
		return fail("INVALID_ARGUMENT")
	}
	if tool == gitLabChangeCommitTool {
		out, err = a.callSnapshot(ctx, s, p, r.key(), in)
	} else {
		out, err = a.workloadApprovalStatus(ctx, s, p, r, in)
	}
	if out.ID != "" {
		w.Header().Set("X-Trace-Id", out.ID)
	}
	if err != nil {
		return fail(gitLabDeliveryCode(err))
	}
	data := gitLabApprovalResult(out)
	if out.Status == "SUCCESS" {
		receipt, err := a.gitLabChangeReceipt(ctx, s, p, r, gid, grant.Account, in.args, out)
		if err != nil {
			return fail(gitLabDeliveryCode(err))
		}
		data["change_receipt"] = receipt
	}
	return employeeToolResult(data)
}

func (a *App) gitLabChangeReceipt(ctx context.Context, s State, p Identity, r Release, gid, account string, args M, out Result) (M, error) {
	check := func(c context.Context) bool { return a.stillAllowed(c, p, r, gid, s.PolicyID) }
	if !check(ctx) {
		return nil, denied
	}
	var blob []byte
	if err := a.DB.QueryRow(ctx, "SELECT CASE WHEN result_until>now() THEN result_data END FROM calls WHERE id=$1 AND instance=$2 AND status='SUCCESS'", out.ID, p.ID).Scan(&blob); err != nil {
		return nil, unavailable
	}
	var rows []M
	if len(blob) != 0 {
		if a.open("result/"+out.ID, blob, &rows) != nil {
			return nil, unavailable
		}
	} else {
		records, number, err := a.routeREST(ctx, s, r, account, p.subject(s.Devices[p.ID]), out.ID, args, "receipt", check)
		if err != nil || number != out.ReceiptID {
			return nil, unavailable
		}
		rows = records
	}
	if len(rows) != 1 || rows[0]["branch"] != "qwenpaw-test/"+p.QwenPawDeliveryRun {
		return nil, downstream
	}
	commit, _ := rows[0]["commit"].(string)
	if !gitlab.ValidCommit(commit) {
		return nil, downstream
	}
	return M{"asset_id": p.QwenPawProject, "branch": rows[0]["branch"], "commit": commit}, nil
}
