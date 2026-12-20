package pilot

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/gitlab"
)

const qwenPawMCP = "POST /mcp/qwenpaw/{service}"

var (
	qwenPawClient = regexp.MustCompile(`^qwenpaw-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	qwenPawUser   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// RegisterQwenPaw enables separate audiences for the Hub's business tools.
func (a *App) RegisterQwenPaw(issuer, secret string) error {
	jira, err := a.newWorkloadAuth(issuer, secret, "/mcp/qwenpaw/jira", qwenPawClient, false)
	if err != nil {
		return err
	}
	oa, err := a.newWorkloadAuth(issuer, secret, "/mcp/qwenpaw/oa", qwenPawClient, false)
	if err != nil {
		return err
	}
	gitlab, err := a.newWorkloadAuth(issuer, secret, "/mcp/qwenpaw/gitlab", qwenPawClient, false)
	if err != nil {
		return err
	}
	gitlabTest, err := a.newWorkloadAuth(issuer, secret, "/mcp/qwenpaw/gitlab-test", qwenPawClient, false)
	if err != nil {
		return err
	}
	a.qwenPawJira, a.qwenPawOA, a.qwenPawGitLab = jira, oa, gitlab
	a.qwenPawGitLabTest = gitlabTest
	return nil
}

func (a *App) qwenPawAuth(service string) *workloadAuth {
	switch service {
	case "jira":
		return a.qwenPawJira
	case "gitlab":
		return a.qwenPawGitLab
	case gitLabTestSystem:
		return a.qwenPawGitLabTest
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

func (o *workloadAuth) identifyQwenPaw(a *App, r *http.Request, s State, service string) (Identity, error) {
	proof := strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ")
	if service == gitLabTestSystem && !proof {
		return Identity{}, unauthorized
	}
	lifetime := time.Minute
	if proof {
		if service != "oa" && service != gitLabTestSystem {
			return Identity{}, unauthorized
		}
		lifetime = 5 * time.Minute
	}
	verified, token, err := o.verify(r, lifetime, proof)
	if err != nil {
		return Identity{}, err
	}
	var claims struct {
		ClientID     string                `json:"client_id"`
		Instance     string                `json:"qwenpaw_instance_id"`
		SubjectType  string                `json:"subject_type"`
		Scope        string                `json:"scope"`
		Generation   string                `json:"workload_generation"`
		DeliveryRun  string                `json:"qwenpaw_delivery_run"`
		Project      string                `json:"qwenpaw_delivery_project"`
		Confirmation *struct{ Jkt string } `json:"cnf"`
	}
	if verified.Claims(&claims) != nil || claims.ClientID != verified.Subject || !valid(claims.Instance) ||
		claims.SubjectType != "workload" || claims.Scope != "mcp:access" || (claims.Confirmation != nil) != proof ||
		!workloadGeneration.MatchString(claims.Generation) {
		return Identity{}, unauthorized
	}
	if service == gitLabTestSystem {
		if !qwenPawUser.MatchString(claims.DeliveryRun) || !gitlab.ValidID(claims.Project) {
			return Identity{}, unauthorized
		}
	} else if claims.DeliveryRun != "" || claims.Project != "" {
		return Identity{}, unauthorized
	}
	for id, d := range s.Devices {
		if d.Platform != "qwenpaw" || d.Agent != claims.Instance || proof && !d.RequireProof ||
			d.Client != verified.Subject || d.Subject != verified.Subject || d.Client != qwenPawClientFor(d.QwenPawEmployeeID) ||
			s.Blocked["device/"+id] {
			continue
		}
		if proof {
			if err := o.consumeProof(a, r, token, claims.Confirmation.Jkt, "qwenpaw-proof:"); err != nil {
				return Identity{}, err
			}
		}
		p := Identity{
			ID: id, Stamp: digest(d), Until: verified.Expiry.Unix(),
			QwenPawGeneration: claims.Generation, QwenPawProof: proof,
			QwenPawDeliveryRun: claims.DeliveryRun, QwenPawProject: claims.Project,
		}
		if err := o.checkPolicy(r.Context(), d.Client, claims.Generation, p.deliveryScope()); err != nil {
			return Identity{}, err
		}
		return p, nil
	}
	return Identity{}, unauthorized
}

func (a *App) qwenPawActive(ctx context.Context, p Identity, d Device, r Release) error {
	if r.System == gitLabTestSystem {
		if d.QwenPawEmployeeID == "" || p.QwenPawDeliveryRun == "" || !p.QwenPawProof || !d.RequireProof {
			return denied
		}
	}
	if d.QwenPawEmployeeID == "" {
		return nil
	}
	auth := a.qwenPawAuth(r.Service)
	if auth == nil || r.Operation != "list" && (!isEmployeeApproval(r) || !p.QwenPawProof || !d.RequireProof) {
		return denied
	}
	return auth.checkPolicy(ctx, d.Client, p.QwenPawGeneration, p.deliveryScope())
}

func (p Identity) deliveryScope() url.Values {
	if p.QwenPawDeliveryRun == "" {
		return nil
	}
	return url.Values{"delivery_run": {p.QwenPawDeliveryRun}, "gitlab_project": {p.QwenPawProject}}
}

func isEmployeeApproval(r Release) bool {
	return isOAProcessing(r) || isGitLabTestPipelineStart(r)
}
