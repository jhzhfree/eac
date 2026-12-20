package pilot

import (
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/gitlab"
)

const (
	gitLabProjectTool   = "get_gitlab_project"
	gitLabMergeListTool = "list_gitlab_merge_requests"
	gitLabMergeTool     = "get_gitlab_merge_request"
	gitLabPipelineTool  = "list_gitlab_pipelines"
	gitLabProjectPath   = "/projects/{projectId}"
)

var gitLabPaths = map[string]string{
	gitLabProjectTool:   gitLabProjectPath,
	gitLabMergeListTool: gitLabProjectPath + "/merge-requests",
	gitLabMergeTool:     gitLabProjectPath + "/merge-requests/{iid}",
	gitLabPipelineTool:  gitLabProjectPath + "/pipelines",
}

func (a *App) employeeGitLabGrant(s State, p Identity, tool, action string) (Release, string) {
	path := gitLabPaths[tool]
	if path == "" {
		return Release{}, ""
	}
	r, _, grant, ok := s.permit(p.ID, "gitlab/"+tool, action, "", time.Now().Unix())
	asset := contract.Field{Type: "string", In: "path", Target: "projectId", Required: true}
	if !ok || r.System != "gitlab" || r.Operation != "list" || r.Contract == nil ||
		r.Contract.Method != http.MethodGet || r.Contract.Path != path ||
		r.Contract.Many || r.Contract.Inputs["asset_id"] != asset || !a.current(&s, r) {
		return Release{}, ""
	}
	project := a.project(s, r, grant.Account)
	if !gitlab.ValidID(project) {
		return Release{}, ""
	}
	return r, project
}

func (a *App) employeeGitLabTools(s State, p Identity) []M {
	tools := []M{}
	for _, tool := range a.catalog(s, p, "gitlab", nil) {
		name := tool["name"].(string)
		_, discoveryProject := a.employeeGitLabGrant(s, p, name, "discover")
		if discoveryProject == "" {
			continue
		}
		_, project := a.employeeGitLabGrant(s, p, name, "invoke")
		delete(tool, "outputSchema") // The employee endpoint returns one object with the effective asset.
		meta := tool["_meta"].(M)
		meta["io.enterprisemcp/invocationGranted"] = project == discoveryProject
		if project == discoveryProject {
			meta["io.enterprisemcp/gitlabProjectGrants"] = []string{project}
		}
		tools = append(tools, tool)
	}
	return tools
}

func validGitLabArguments(tool string, args M) bool {
	if raw, exists := args["page"]; exists {
		page, _ := raw.(float64)
		if page < 1 || page > 100 || page != float64(int(page)) {
			return false
		}
	}
	switch tool {
	case gitLabMergeTool:
		iid, _ := args["iid"].(string)
		return gitlab.ValidID(iid)
	case gitLabMergeListTool:
		if raw, exists := args["state"]; exists {
			state, _ := raw.(string)
			return slices.Contains([]string{"opened", "closed", "merged", "all"}, state)
		}
	case gitLabPipelineTool:
		if raw, exists := args["status"]; exists {
			status, _ := raw.(string)
			if !gitlab.ValidStatus(status) {
				return false
			}
		}
		if raw, exists := args["ref"]; exists {
			ref, _ := raw.(string)
			return gitlab.ValidRef(ref)
		}
	}
	return true
}

func (a *App) callEmployeeGitLab(w http.ResponseWriter, req *http.Request, s State, p Identity, tool string, raw json.RawMessage) M {
	ctx := req.Context()
	failure := a.gitLabToolFailure(w, req, p)
	r, project := a.employeeGitLabGrant(s, p, tool, "invoke")
	if project == "" {
		return failure("ASSET_UNAVAILABLE")
	}
	in, err := r.parseInput(raw)
	if err != nil || !r.accepts(in) || !validGitLabArguments(tool, in.args) {
		return failure("INVALID_ARGUMENT")
	}
	if in.args["asset_id"] != project {
		return failure("ASSET_UNAVAILABLE")
	}
	out, err := a.callSnapshot(ctx, s, p, r.key(), in)
	if out.ID != "" {
		w.Header().Set("X-Trace-Id", out.ID)
	}
	if err == denied || err == business || err == unauthorized {
		return failure("ASSET_UNAVAILABLE")
	}
	if err != nil || out.Status != "SUCCESS" || out.Records == nil || len(*out.Records) != 1 {
		return failure("UPSTREAM_UNAVAILABLE")
	}
	data := (*out.Records)[0]
	data["asset_id"] = project
	return employeeToolResult(data)
}

func (a *App) gitLabToolFailure(w http.ResponseWriter, req *http.Request, p Identity) func(string) M {
	return func(code string) M {
		if a.event(req.Context(), p.ID, "reject", w.Header().Get("X-Trace-Id"), M{"reason": code}) != nil {
			code = "UPSTREAM_UNAVAILABLE"
		}
		return M{"isError": true, "content": []M{{"type": "text", "text": code}}, "structuredContent": M{"code": code}}
	}
}
