package pilot

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	jiraIssueTool   = "get_jira_issue"
	jiraListTool    = "list_jira_issues"
	jiraRecentLimit = 10
)

var (
	jiraProjectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)
	jiraIssueKey   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}-[1-9][0-9]{0,17}$`)
)

func (a *App) employeeJiraGrant(s State, p Identity, tool, action string) (Release, string) {
	if tool != jiraIssueTool && tool != jiraListTool {
		return Release{}, ""
	}
	r, _, grant, ok := s.permit(p.ID, "jira/"+tool, action, "", time.Now().Unix())
	if !ok || r.Operation != "list" || r.Contract == nil || r.Contract.Method != http.MethodGet || !a.current(&s, r) {
		return Release{}, ""
	}
	project := a.project(s, r, grant.Account)
	if !jiraProjectKey.MatchString(project) {
		return Release{}, ""
	}
	return r, project
}

func (a *App) employeeJiraTools(s State, p Identity) []M {
	tools := []M{}
	for _, tool := range a.catalog(s, p, "jira", nil) {
		name := tool["name"].(string)
		if _, project := a.employeeJiraGrant(s, p, name, "discover"); project == "" {
			continue
		}
		_, invoke := a.employeeJiraGrant(s, p, name, "invoke")
		meta := tool["_meta"].(M)
		delete(tool, "outputSchema") // The employee tools return projected issue summaries.
		// Existing Hub clients use this metadata to discover their granted projects.
		meta["io.enterprisemcp/invocationGranted"] = invoke != ""
		if invoke != "" {
			meta["io.enterprisemcp/jiraProjectGrants"] = []string{invoke}
		}
		tools = append(tools, tool)
	}
	return tools
}

func (a *App) callEmployeeJira(w http.ResponseWriter, req *http.Request, s State, p Identity, tool string, raw json.RawMessage) M {
	ctx := req.Context()
	failure := func(code string) M {
		if a.event(ctx, p.ID, "reject", w.Header().Get("X-Trace-Id"), M{"reason": code}) != nil {
			code = "UPSTREAM_UNAVAILABLE"
		}
		return M{"isError": true, "content": []M{{"type": "text", "text": code}}, "structuredContent": M{"code": code}}
	}
	r, project := a.employeeJiraGrant(s, p, tool, "invoke")
	var args struct {
		Project string `json:"asset_id"`
		Issue   string `json:"issue_key"`
	}
	if project == "" || decode(bytes.NewReader(raw), &args) != nil || args.Project != project ||
		tool == jiraIssueTool && !jiraIssueInProject(args.Issue, project) || tool == jiraListTool && args.Issue != "" {
		return failure("ASSET_UNAVAILABLE")
	}
	in, err := r.parseInput(raw)
	if err != nil {
		return failure("ASSET_UNAVAILABLE")
	}
	out, err := a.callSnapshot(ctx, s, p, r.key(), in)
	if out.ID != "" {
		w.Header().Set("X-Trace-Id", out.ID)
	}
	if err == denied || err == business || err == unauthorized {
		return failure("ASSET_UNAVAILABLE")
	}
	if err != nil || out.Status != "SUCCESS" || out.Records == nil {
		return failure("UPSTREAM_UNAVAILABLE")
	}
	rows := *out.Records
	var data M
	if tool == jiraIssueTool {
		if len(rows) == 0 {
			return failure("ASSET_UNAVAILABLE")
		}
		if len(rows) != 1 || rows[0]["issue_key"] != args.Issue {
			return failure("INVALID_UPSTREAM_RESULT")
		}
		data = jiraIssueFields(rows[0], project)
		if data == nil {
			return failure("INVALID_UPSTREAM_RESULT")
		}
		data["asset_id"] = project
	} else {
		issues := make([]M, 0, min(len(rows), jiraRecentLimit))
		seen := map[string]bool{}
		for _, row := range rows[:min(len(rows), jiraRecentLimit)] {
			issue := jiraIssueFields(row, project)
			if issue == nil || seen[issue["issue_key"].(string)] {
				return failure("INVALID_UPSTREAM_RESULT")
			}
			seen[issue["issue_key"].(string)] = true
			issues = append(issues, issue)
		}
		data = M{"asset_id": project, "issues": issues, "has_more": len(rows) > jiraRecentLimit}
	}
	content, _ := json.Marshal(data)
	return M{"isError": false, "content": []M{{"type": "text", "text": string(content)}}, "structuredContent": data}
}

func jiraIssueInProject(issue, project string) bool {
	return jiraIssueKey.MatchString(issue) && strings.HasPrefix(issue, project+"-")
}

func jiraIssueFields(row M, project string) M {
	issue, ok := row["issue_key"].(string)
	if !ok || !jiraIssueInProject(issue, project) {
		return nil
	}
	fields := M{"issue_key": issue}
	for name, limit := range map[string]int{"summary": 256, "status": 120, "issue_type": 120} {
		v, ok := row[name].(string)
		if !ok || strings.TrimSpace(v) == "" || len([]rune(v)) > limit {
			return nil
		}
		fields[name] = v
	}
	return fields
}
