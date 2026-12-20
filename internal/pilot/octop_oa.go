package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
)

const (
	oaReadTool   = "get_oa_work_order"
	oaSubmitTool = "submit_oa_processing"
	oaStatusTool = "get_oa_processing_status"
	oaOrderPath  = "/work-orders/{orderId}"
	oaSubmitPath = oaOrderPath + "/decisions"
	oaMaxVersion = 9007199254740991
	oaCommentMax = 500
)

var (
	oaProject        = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)
	oaOrder          = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}-[1-9][0-9]{0,17}$`)
	oaID             = regexp.MustCompile(`^[a-f0-9]{48}$`)
	oaVersionChanged = errors.New("OA_WORK_ORDER_VERSION_CHANGED")
)

func isOAProcessing(r Release) bool {
	return r.key() == "oa/"+oaSubmitTool && r.System == "oa" && r.Operation == "submit" &&
		r.Contract != nil && r.Contract.Method == http.MethodPost && r.Contract.Path == oaSubmitPath
}

func (a *App) employeeOAGrant(s State, p Identity, tool, action string) (Release, string) {
	if tool != oaReadTool && tool != oaSubmitTool {
		return Release{}, ""
	}
	d := s.Devices[p.ID]
	if tool == oaSubmitTool && d.QwenPawEmployeeID != "" && (!p.QwenPawProof || !d.RequireProof) {
		return Release{}, ""
	}
	r, _, grant, ok := s.permit(p.ID, "oa/"+tool, action, "", time.Now().Unix())
	if !ok || r.System != "oa" || r.Contract == nil || !a.current(&s, r) {
		return Release{}, ""
	}
	if tool == oaReadTool && (r.Operation != "list" || r.Contract.Method != http.MethodGet || r.Contract.Path != oaOrderPath) ||
		tool == oaSubmitTool && !isOAProcessing(r) {
		return Release{}, ""
	}
	project := a.project(s, r, grant.Account)
	if !oaProject.MatchString(project) {
		return Release{}, ""
	}
	return r, project
}

func (a *App) employeeOATools(s State, p Identity) []M {
	tools := []M{}
	qwenPaw := s.Devices[p.ID].QwenPawEmployeeID != ""
	for _, tool := range a.catalog(s, p, "oa", nil) {
		name := tool["name"].(string)
		r, discovered := a.employeeOAGrant(s, p, name, "discover")
		if discovered == "" {
			continue
		}
		_, project := a.employeeOAGrant(s, p, name, "invoke")
		delete(tool, "outputSchema")
		if qwenPaw && name == oaSubmitTool {
			tool["inputSchema"] = oaApplicationSchema(r, true)
		}
		tool["_meta"].(M)["eac/oaProject"] = project
		tools = append(tools, tool)
	}
	if r, project := a.employeeOAGrant(s, p, oaSubmitTool, "invoke"); project != "" {
		schema := M{"type": "object", "required": []string{"invocation_id"}, "additionalProperties": false,
			"properties": M{"invocation_id": M{"type": "string", "pattern": oaID.String()}}}
		if qwenPaw {
			schema = oaApplicationSchema(r, false)
		}
		tools = append(tools, M{
			"name": oaStatusTool, "description": "Check your processing request and reconcile a missing receipt",
			"annotations": M{"readOnlyHint": true}, "_meta": M{"eac/oaProject": project},
			"inputSchema": schema,
		})
		if qwenPaw {
			tools = append(tools,
				M{"name": oaTimelineTool, "description": "Read the approval timeline for your OA application",
					"annotations": M{"readOnlyHint": true}, "inputSchema": schema},
				M{"name": oaWithdrawTool, "description": "Withdraw your OA application before dispatch", "inputSchema": schema},
				M{"name": oaReconcileTool, "description": "Ask an operator to reconcile an unknown OA result", "inputSchema": schema},
			)
		}
	}
	return tools
}

func (a *App) callEmployeeOA(w http.ResponseWriter, req *http.Request, s State, p Identity, name string, raw json.RawMessage) M {
	ctx := req.Context()
	failure := func(code string) M {
		if a.event(ctx, p.ID, "reject", w.Header().Get("X-Trace-Id"), M{"reason": code}) != nil {
			code = "UPSTREAM_UNAVAILABLE"
		}
		return M{"isError": true, "content": []M{{"type": "text", "text": code}}, "structuredContent": M{"code": code}}
	}
	if !contract.Unique(raw, false) {
		return failure("INVALID_ARGUMENT")
	}
	qwenPaw := s.Devices[p.ID].QwenPawEmployeeID != ""
	if qwenPaw && name != oaReadTool && !p.QwenPawProof {
		return failure("OA_ACCESS_DENIED")
	}
	var out Result
	var err error
	if name == oaStatusTool && !qwenPaw {
		var query struct {
			ID string `json:"invocation_id"`
		}
		if decode(bytes.NewReader(raw), &query) != nil || !oaID.MatchString(query.ID) {
			return failure("INVALID_ARGUMENT")
		}
		out, err = a.status(ctx, p, query.ID)
	} else {
		tool := name
		if qwenPaw && oaApprovalTool(name) {
			tool = oaSubmitTool
		}
		r, project := a.employeeOAGrant(s, p, tool, "invoke")
		if project == "" {
			return failure("OA_ACCESS_DENIED")
		}
		var args oaEmployeeArguments
		if decode(bytes.NewReader(raw), &args) != nil || !oaOrder.MatchString(args.Order) {
			return failure("INVALID_ARGUMENT")
		}
		if args.Project != project || !strings.HasPrefix(args.Order, project+"-") {
			return failure("OA_ACCESS_DENIED")
		}
		in, parseErr := r.parseInput(raw)
		if args.Previous != "" && (!qwenPaw || tool != oaSubmitTool || !oaID.MatchString(args.Previous)) ||
			args.Prior != nil && (!qwenPaw || name != oaSubmitTool || args.Previous == "") {
			return failure("INVALID_ARGUMENT")
		}
		if qwenPaw && tool == oaSubmitTool {
			delete(in.args, "previous_invocation_id")
			delete(in.args, "previous_application")
		}
		if parseErr != nil || !oaInput(in, tool == oaSubmitTool, args.Version, args.Action, args.Comment) {
			return failure("INVALID_ARGUMENT")
		}
		if tool == oaSubmitTool {
			// One application per work order version in this employee's approved binding.
			// The ledger compares the full payload on retries, including the action and comment.
			in.Key = oaApplicationKey(project, args.Order, args.Version, args.Previous)
			if name == oaSubmitTool || name == oaWithdrawTool || name == oaReconcileTool {
				if err = a.qwenPawOAWriteActive(ctx, p, s.Devices[p.ID], r); err != nil {
					return failure(oaFailureCode(err))
				}
			}
			if name == oaSubmitTool {
				if args.Previous != "" {
					err = a.verifyOAReapplication(ctx, s, p, r, args)
				}
				if err == nil {
					err = a.validateNewOAApplication(ctx, s, p, in.Key, project, args.Order, args.Version)
				}
			}
			if err != nil {
				return failure(oaFailureCode(err))
			}
		}
		if qwenPaw && oaApprovalTool(name) {
			data, err := a.qwenPawOAAction(ctx, s, p, r, name, args.Order, in)
			if err != nil {
				return failure(oaFailureCode(err))
			}
			w.Header().Set("X-Trace-Id", data["invocation_id"].(string))
			return employeeToolResult(data)
		}
		out, err = a.callSnapshot(ctx, s, p, r.key(), in)
		if err == nil && name == oaReadTool {
			w.Header().Set("X-Trace-Id", out.ID)
			data := oaOrderRecord(out, args.Order)
			if data == nil {
				return failure("INVALID_UPSTREAM_RESULT")
			}
			data["asset_id"] = project
			return employeeToolResult(data)
		}
	}
	if out.ID != "" {
		w.Header().Set("X-Trace-Id", out.ID)
	}
	if err != nil {
		return failure(oaFailureCode(err))
	}
	data := M{"invocation_id": out.ID, "status": out.Status}
	if out.ReceiptID != 0 {
		data["receipt_id"] = out.ReceiptID
	}
	if qwenPaw && out.ExpiresAt != nil {
		data["expires_at"] = out.ExpiresAt
	}
	return employeeToolResult(data)
}

func oaFailureCode(err error) string {
	switch err {
	case denied, business, unauthorized:
		return "OA_ACCESS_DENIED"
	case mismatch:
		return "OA_APPLICATION_CONFLICT"
	case oaApprovalConflict:
		return err.Error()
	case approvalMissing:
		return "OA_APPLICATION_NOT_FOUND"
	case oaVersionChanged:
		return err.Error()
	case invalid:
		return "INVALID_ARGUMENT"
	default:
		return "UPSTREAM_UNAVAILABLE"
	}
}

// An existing application goes straight to the ledger's payload and grant checks.
// Only a new application needs to read the current assignment and version from OA.
func (a *App) validateNewOAApplication(ctx context.Context, s State, p Identity, key, project, order string, version int64) error {
	exists := func() (bool, error) {
		var found bool
		err := a.DB.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM calls WHERE instance=$1 AND tool=$2 AND request_key=$3)", p.ID, "oa/"+oaSubmitTool, key).Scan(&found)
		return found, err
	}
	if found, err := exists(); err != nil || found {
		return err
	}
	r, assigned := a.employeeOAGrant(s, p, oaReadTool, "invoke")
	if assigned != project {
		return denied
	}
	result, err := a.callSnapshot(ctx, s, p, r.key(), Input{args: M{"asset_id": project, "work_order_id": order}})
	if err != nil {
		return err
	}
	record := oaOrderRecord(result, order)
	actual, ok := record["version"].(float64)
	if !ok || actual < 1 || actual > oaMaxVersion || float64(int64(actual)) != actual {
		return downstream
	}
	if int64(actual) != version {
		if found, err := exists(); err != nil || found {
			return err
		}
		return oaVersionChanged
	}
	return nil
}

func oaOrderRecord(out Result, order string) M {
	if out.Status != "SUCCESS" || out.Records == nil || len(*out.Records) != 1 || (*out.Records)[0]["work_order_id"] != order {
		return nil
	}
	return (*out.Records)[0]
}

func oaInput(in Input, submit bool, version int64, action, comment string) bool {
	if !submit {
		return len(in.args) == 2
	}
	return len(in.args) == 5 && version > 0 && version <= oaMaxVersion &&
		(action == "COMPLETE" || action == "RETURN") && len([]rune(comment)) <= oaCommentMax &&
		strings.TrimSpace(comment) != ""
}

func employeeToolResult(data M) M {
	content, _ := json.Marshal(data)
	return M{"isError": false, "content": []M{{"type": "text", "text": string(content)}}, "structuredContent": data}
}
