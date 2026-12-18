package pilot

import "time"

// Policy is an immutable, versioned restriction overlay. It can never issue a grant.
type Policy struct {
	Environment  string
	MaxRisk      string
	Organization string
	Account      string
	DeniedTools  []string
}

func risk(op string) string {
	switch op {
	case "list":
		return "R0"
	case "create":
		return "R1"
	case "submit":
		return "R2"
	}
	return ""
}
func (v Policy) allows(d Device, r Release, g Grant, x System) bool {
	if v.Environment == "" || v.Environment != x.Environment || v.Organization != "" && d.Organization != v.Organization || v.Account != "" && g.Account != v.Account {
		return false
	}
	if v.MaxRisk != "R0" && v.MaxRisk != "R1" && v.MaxRisk != "R2" || risk(r.Operation) == "" || risk(r.Operation) > v.MaxRisk {
		return false
	}
	for _, key := range v.DeniedTools {
		if key == r.key() {
			return false
		}
	}
	return true
}
func (s State) policyAllows(d Device, r Release, g Grant) bool {
	if s.PolicyID == "" {
		return s.evaluator == nil && r.Operation != "submit"
	}
	v, ok := s.Policies[s.PolicyID]
	if !ok || digest(v.Rule) != s.PolicyID || !v.Approved || !v.Rule.allows(d, r, g, s.Systems[r.System]) {
		return false
	}
	if s.evaluator == nil {
		return true
	}
	allowed, e := s.evaluator.Evaluate(v.Rule, d.Organization, r.Manifest, g, s.Systems[r.System])
	return e == nil && allowed
}

// PolicyEvaluator is a synchronous, local restriction plugin. It receives no credentials.
type PolicyEvaluator interface {
	Evaluate(policy Policy, organization string, release Manifest, grant Grant, system System) (bool, error)
}

type PolicyVersion struct {
	Rule     Policy
	Author   string
	Approved bool
}

func (a *App) preview(s State, u Actor, c Command) M {
	key := c.ID
	r := s.Releases[s.route(key, c.Grant.Instance)]
	if scope := a.scope(u); scope != "" && scope != r.System {
		return M{"allow": false, "reason": "SYSTEM_SCOPE"}
	}
	action := c.Grant.Action
	if action != "discover" && action != "invoke" {
		return M{"allow": false, "reason": "INVALID_ACTION"}
	}
	_, gid, _, ok := s.permit(c.Grant.Instance, key, action, c.Grant.Delegate, time.Now().Unix())
	reason := "NO_EFFECTIVE_GRANT"
	if !s.live(r, c.Grant.Instance) || !a.current(&s, r) {
		ok = false
		reason = "INACTIVE_RELEASE"
	} else if ok {
		reason = "MATCHED"
		if r.Operation == "submit" {
			reason = "PROOF_AND_APPROVAL_REQUIRED"
		}
	}
	return M{"allow": ok, "reason": reason, "grant": gid, "policy": s.PolicyID, "revision": r.ID, "risk": risk(r.Operation)}
}
