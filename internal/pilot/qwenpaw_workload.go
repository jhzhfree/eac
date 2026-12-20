package pilot

import (
	"context"
	"net/http"
	"regexp"
	"time"
)

const qwenPawMCP = "POST /mcp/qwenpaw/{service}"

var (
	qwenPawClient = regexp.MustCompile(`^qwenpaw-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	qwenPawUser   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// RegisterQwenPaw enables separate audiences for the Hub's employee read tools.
func (a *App) RegisterQwenPaw(issuer, secret string) error {
	jira, err := a.newWorkloadAuth(issuer, secret, "/mcp/qwenpaw/jira", qwenPawClient, false)
	if err != nil {
		return err
	}
	oa, err := a.newWorkloadAuth(issuer, secret, "/mcp/qwenpaw/oa", qwenPawClient, false)
	if err != nil {
		return err
	}
	a.qwenPawJira, a.qwenPawOA = jira, oa
	return nil
}

func (a *App) qwenPawAuth(service string) *workloadAuth {
	switch service {
	case "jira":
		return a.qwenPawJira
	case "oa":
		return a.qwenPawOA
	default:
		return nil
	}
}

func qwenPawClientFor(employee string) string {
	if !qwenPawUser.MatchString(employee) {
		return ""
	}
	return "qwenpaw-" + employee[:8] + "-" + employee[8:12] + "-" + employee[12:16] + "-" + employee[16:20] + "-" + employee[20:]
}

func (o *workloadAuth) identifyQwenPaw(r *http.Request, s State) (Identity, error) {
	verified, _, err := o.verify(r, time.Minute)
	if err != nil {
		return Identity{}, err
	}
	var claims struct {
		ClientID     string `json:"client_id"`
		Instance     string `json:"qwenpaw_instance_id"`
		SubjectType  string `json:"subject_type"`
		Scope        string `json:"scope"`
		Generation   string `json:"workload_generation"`
		Confirmation any    `json:"cnf"`
	}
	if verified.Claims(&claims) != nil || claims.ClientID != verified.Subject || !valid(claims.Instance) ||
		claims.SubjectType != "workload" || claims.Scope != "mcp:access" || claims.Confirmation != nil ||
		!workloadGeneration.MatchString(claims.Generation) {
		return Identity{}, unauthorized
	}
	for id, d := range s.Devices {
		if d.Platform != "qwenpaw" || d.Agent != claims.Instance || d.RequireProof ||
			d.Client != verified.Subject || d.Subject != verified.Subject || d.Client != qwenPawClientFor(d.QwenPawEmployeeID) ||
			s.Blocked["device/"+id] {
			continue
		}
		if err := o.active(r.Context(), d.Client, claims.Generation); err != nil {
			return Identity{}, err
		}
		return Identity{ID: id, Stamp: digest(d), Until: verified.Expiry.Unix(), QwenPawGeneration: claims.Generation}, nil
	}
	return Identity{}, unauthorized
}

func (a *App) qwenPawActive(ctx context.Context, p Identity, d Device, r Release) error {
	if d.QwenPawEmployeeID == "" {
		return nil
	}
	auth := a.qwenPawAuth(r.Service)
	if auth == nil || r.Operation != "list" {
		return denied
	}
	return auth.active(ctx, d.Client, p.QwenPawGeneration)
}
