package pilot

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/gitlab"
)

const (
	gitLabTestSystem       = "gitlab-test"
	gitLabTestStartTool    = "start_gitlab_test_pipeline"
	gitLabTestApprovalTool = "get_gitlab_test_pipeline_approval"
	gitLabTestStatusTool   = "get_gitlab_test_pipeline"
	gitLabTestStartPath    = gitLabProjectPath + "/test-pipelines"
	gitLabTestStatusPath   = gitLabTestStartPath + "/{pipelineId}"
)

var gitLabTestStartInputs = map[string]contract.Field{
	"asset_id": {Type: "string", In: "path", Target: "projectId", Required: true},
	"run_id":   {Type: "string", In: "body", Target: "runId", Required: true},
	"branch":   {Type: "string", In: "body", Target: "branch", Required: true},
	"commit":   {Type: "string", In: "body", Target: "commit", Required: true},
}

var gitLabTestStatusInputs = map[string]contract.Field{
	"asset_id":    {Type: "string", In: "path", Target: "projectId", Required: true},
	"pipeline_id": {Type: "string", In: "path", Target: "pipelineId", Required: true},
	"branch":      {Type: "string", In: "query", Target: "branch", Required: true},
	"commit":      {Type: "string", In: "query", Target: "commit", Required: true},
}

func isGitLabTestPipelineStart(r Release) bool {
	return r.key() == gitLabTestSystem+"/"+gitLabTestStartTool && r.System == gitLabTestSystem && r.Operation == "submit" &&
		r.Contract != nil && r.Contract.Method == http.MethodPost && r.Contract.Path == gitLabTestStartPath &&
		maps.Equal(r.Contract.Inputs, gitLabTestStartInputs)
}

func isGitLabTestPipelineRead(r Release) bool {
	return r.key() == gitLabTestSystem+"/"+gitLabTestStatusTool && r.System == gitLabTestSystem && r.Operation == "list" &&
		r.Contract != nil && r.Contract.Method == http.MethodGet && r.Contract.Path == gitLabTestStatusPath &&
		!r.Contract.Many && maps.Equal(r.Contract.Inputs, gitLabTestStatusInputs)
}

func (a *App) callGitLabTestDelivery(w http.ResponseWriter, req *http.Request, s State, p Identity, tool string, raw json.RawMessage) M {
	fail := a.gitLabToolFailure(w, req, p)
	switch tool {
	case gitLabTestStartTool, gitLabTestApprovalTool, gitLabTestStatusTool:
	default:
		return fail("ASSET_UNAVAILABLE")
	}
	if p.QwenPawDeliveryRun == "" || !p.QwenPawProof {
		return fail("ASSET_UNAVAILABLE")
	}
	if p.QwenPawObserve && tool == gitLabTestStartTool {
		return fail("ASSET_UNAVAILABLE")
	}
	if p.QwenPawLegacyPipeline != "" {
		if tool != gitLabTestStatusTool {
			return fail("ASSET_UNAVAILABLE")
		}
		var query struct {
			Asset  string `json:"asset_id"`
			Run    string `json:"run_id"`
			Branch string `json:"branch"`
			Commit string `json:"commit"`
		}
		if !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &query) != nil ||
			!gitlab.ValidTestBranch(query.Branch) || !gitlab.ValidCommit(query.Commit) {
			return fail("INVALID_ARGUMENT")
		}
		if query.Asset != p.QwenPawProject || query.Run != p.QwenPawDeliveryRun {
			return fail("ASSET_UNAVAILABLE")
		}
		return a.gitLabTestPipelineResult(w, req, s, p, p.QwenPawLegacyPipeline, query.Branch, query.Commit)
	}
	ctx := req.Context()
	start, _, grant, ok := s.permit(p.ID, gitLabTestSystem+"/"+gitLabTestStartTool, "invoke", "", time.Now().Unix())
	if !ok || !isGitLabTestPipelineStart(start) || !a.current(&s, start) || a.project(s, start, grant.Account) != p.QwenPawProject {
		return fail("ASSET_UNAVAILABLE")
	}
	in, err := start.parseInput(raw)
	if err != nil || in.Key != "" {
		return fail("INVALID_ARGUMENT")
	}
	if in.args["run_id"] != p.QwenPawDeliveryRun || in.args["asset_id"] != p.QwenPawProject {
		return fail("ASSET_UNAVAILABLE")
	}
	branch, _ := in.args["branch"].(string)
	commit, _ := in.args["commit"].(string)
	in.Key = p.QwenPawDeliveryRun
	if !gitlab.ValidTestBranch(branch) || !gitlab.ValidCommit(commit) || !start.accepts(in) {
		return fail("INVALID_ARGUMENT")
	}

	var out Result
	if tool == gitLabTestStartTool {
		out, err = a.callSnapshot(ctx, s, p, start.key(), in)
	} else {
		out, err = a.workloadApprovalStatus(ctx, s, p, start, in)
	}
	if out.ID != "" {
		w.Header().Set("X-Trace-Id", out.ID)
	}
	if err != nil {
		return fail(gitLabDeliveryCode(err))
	}
	if tool != gitLabTestStatusTool {
		return employeeToolResult(gitLabApprovalResult(out))
	}
	if out.Status != "SUCCESS" || out.ReceiptID < 1 {
		return fail("GITLAB_PIPELINE_NOT_STARTED")
	}
	return a.gitLabTestPipelineResult(w, req, s, p, strconv.FormatInt(out.ReceiptID, 10), branch, commit)
}

func (a *App) gitLabTestPipelineResult(w http.ResponseWriter, req *http.Request, s State, p Identity, pipelineID, branch, commit string) M {
	fail := a.gitLabToolFailure(w, req, p)
	read, _, readGrant, ok := s.permit(p.ID, gitLabTestSystem+"/"+gitLabTestStatusTool, "invoke", "", time.Now().Unix())
	if !ok || !isGitLabTestPipelineRead(read) || a.project(s, read, readGrant.Account) != p.QwenPawProject {
		return fail("ASSET_UNAVAILABLE")
	}
	result, err := a.callSnapshot(req.Context(), s, p, read.key(), Input{args: M{
		"asset_id": p.QwenPawProject, "pipeline_id": pipelineID, "branch": branch, "commit": commit,
	}})
	if err != nil {
		return fail(gitLabDeliveryCode(err))
	}
	if result.Records == nil || len(*result.Records) != 1 || result.Status != "SUCCESS" {
		return fail("UPSTREAM_UNAVAILABLE")
	}
	data := (*result.Records)[0]
	data["asset_id"], data["pipeline_id"] = p.QwenPawProject, pipelineID
	return employeeToolResult(data)
}

func gitLabApprovalResult(out Result) M {
	data := M{"invocation_id": out.ID, "status": out.Status, "expires_at": out.ExpiresAt}
	if out.ReceiptID > 0 {
		data["receipt_id"] = out.ReceiptID
	}
	return data
}

func gitLabDeliveryCode(err error) string {
	switch err {
	case denied, business, unauthorized:
		return "ASSET_UNAVAILABLE"
	case invalid:
		return "INVALID_ARGUMENT"
	case mismatch:
		return "GITLAB_APPROVAL_CONFLICT"
	case approvalMissing:
		return "GITLAB_APPROVAL_NOT_FOUND"
	default:
		return "UPSTREAM_UNAVAILABLE"
	}
}
