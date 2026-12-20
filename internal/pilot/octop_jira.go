package pilot

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/jira"
)

const (
	jiraIssueTool  = "get_jira_issue"
	jiraListTool   = "list_jira_issues"
	jiraSearchTool = "search_jira_issues"
)

var jiraSearchInputs = map[string]contract.Field{
	"asset_id":            {Type: "string", In: "query", Target: "projectKey", Required: true},
	"start_at":            {Type: "integer", In: "query", Target: "startAt", Default: "0"},
	"updated_within_days": {Type: "integer", In: "query", Target: "updatedWithinDays"},
}

func (a *App) employeeJiraGrant(s State, p Identity, tool, action string) (Release, string) {
	if tool != jiraIssueTool && tool != jiraListTool && tool != jiraSearchTool {
		return Release{}, ""
	}
	r, _, grant, ok := s.permit(p.ID, "jira/"+tool, action, "", time.Now().Unix())
	if !ok || r.Operation != "list" || r.Contract == nil || r.Contract.Method != http.MethodGet || !a.current(&s, r) {
		return Release{}, ""
	}
	if tool == jiraSearchTool && (r.Contract.Path != "/issues" || r.Contract.Many ||
		!maps.Equal(r.Contract.Inputs, jiraSearchInputs)) {
		return Release{}, ""
	}
	project := a.project(s, r, grant.Account)
	if !jira.ValidProject(project) {
		return Release{}, ""
	}
	return r, project
}

func (a *App) employeeJiraTools(s State, p Identity) []M {
	tools := []M{}
	for _, tool := range a.catalog(s, p, "jira", nil) {
		name := tool["name"].(string)
		_, discovered := a.employeeJiraGrant(s, p, name, "discover")
		if discovered == "" {
			continue
		}
		_, invoke := a.employeeJiraGrant(s, p, name, "invoke")
		meta := tool["_meta"].(M)
		delete(tool, "outputSchema") // The employee tools return projected issue summaries.
		// Existing Hub clients use this metadata to discover their granted projects.
		meta["io.enterprisemcp/invocationGranted"] = invoke == discovered
		if invoke == discovered {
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
		Start   *int   `json:"start_at"`
		Window  *int   `json:"updated_within_days"`
	}
	if project == "" {
		return failure("ASSET_UNAVAILABLE")
	}
	invalidArgs := "ASSET_UNAVAILABLE"
	if tool == jiraSearchTool {
		invalidArgs = "INVALID_ARGUMENT"
	}
	if decode(bytes.NewReader(raw), &args) != nil {
		return failure(invalidArgs)
	}
	if args.Project != project {
		return failure("ASSET_UNAVAILABLE")
	}
	in, err := r.parseInput(raw)
	if err != nil || !r.accepts(in) {
		return failure(invalidArgs)
	}
	start := 0
	if tool == jiraSearchTool {
		if args.Start != nil {
			start = *args.Start
		}
		if start < 0 || start > jira.MaxOffset || args.Issue != "" ||
			args.Window != nil && !jira.ValidWindow(*args.Window) {
			return failure("INVALID_ARGUMENT")
		}
	} else if args.Start != nil || args.Window != nil ||
		tool == jiraIssueTool && !jira.IssueInProject(args.Issue, project) ||
		tool == jiraListTool && args.Issue != "" {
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
	switch tool {
	case jiraIssueTool:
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
	case jiraSearchTool:
		data = jiraSearchPage(rows, project, start)
		if data == nil {
			return failure("INVALID_UPSTREAM_RESULT")
		}
	case jiraListTool:
		issues := jiraIssues(rows[:min(len(rows), jira.PageSize)], project)
		if issues == nil {
			return failure("INVALID_UPSTREAM_RESULT")
		}
		data = M{"asset_id": project, "issues": issues, "has_more": len(rows) > jira.PageSize}
	}
	return employeeToolResult(data)
}

func jiraSearchPage(rows []M, project string, start int) M {
	if len(rows) != 1 {
		return nil
	}
	row := rows[0]
	items, itemsOK := row["items"].([]any)
	more, moreOK := row["has_more"].(bool)
	if !itemsOK || !moreOK || row["start_at"] != float64(start) || len(items) > jira.PageSize ||
		more && (len(items) == 0 || start+len(items) > jira.MaxOffset) {
		return nil
	}
	records := make([]M, 0, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			return nil
		}
		records = append(records, record)
	}
	issues := jiraIssues(records, project)
	if issues == nil {
		return nil
	}
	return M{"asset_id": project, "start_at": start, "issues": issues, "has_more": more}
}

func jiraIssues(rows []M, project string) []M {
	items := make([]M, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		data := jiraIssueFields(row, project)
		if data == nil {
			return nil
		}
		key := data["issue_key"].(string)
		if seen[key] {
			return nil
		}
		seen[key] = true
		items = append(items, data)
	}
	return items
}

func jiraIssueFields(row M, project string) M {
	issue, ok := row["issue_key"].(string)
	if !ok || !jira.IssueInProject(issue, project) {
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
