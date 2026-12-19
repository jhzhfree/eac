package pilot

// Revisions share the control row lock and version with grant approvals.
// Each activation uses a fresh ID, even if the rules match an older version.
type ruleRevision struct {
	Base     string      `json:"base,omitempty"`
	ID       string      `json:"id"`
	Rules    reviewRules `json:"rules"`
	Author   string      `json:"author"`
	Reviewer string      `json:"reviewer,omitempty"`
}

func (a *App) effectiveRules(s *State) ruleRevision {
	if s.ReviewActive != nil {
		return *s.ReviewActive
	}
	p := a.rules()
	id := digest(p)
	if p.Systems == nil {
		p.Systems = map[string]string{}
	}
	return ruleRevision{ID: id, Rules: p}
}

func (a *App) manageRules(s *State, u Actor, c Command) (M, error) {
	active := a.effectiveRules(s)
	var next ruleRevision
	if c.Action == "reviewPolicyDraft" {
		if c.ReviewRules == nil || !c.ReviewRules.valid() {
			return nil, invalid
		}
		if c.ID != active.ID || s.ReviewPending != nil || digest(active.Rules) == digest(*c.ReviewRules) {
			return nil, conflict
		}
		next = ruleRevision{Base: active.ID, Rules: *c.ReviewRules, Author: u.ID, ID: digest([]any{"rules-v1", active.ID, s.Version, a.Epoch, c.ReviewRules, u.ID})}
		s.ReviewPending = &next
	} else {
		if c.ReviewRules != nil {
			return nil, invalid
		}
		if s.ReviewPending == nil || c.ID != s.ReviewPending.ID {
			return nil, conflict
		}
		next = *s.ReviewPending
		if c.Action != "reviewPolicyReject" && next.Base != active.ID {
			return nil, conflict
		}
		if next.Author == u.ID {
			return nil, denied
		}
		switch c.Action {
		case "reviewPolicyReject":
			s.ReviewPending = nil
		case "reviewPolicyApprove":
			if next.Reviewer != "" {
				return nil, conflict
			}
			next.Reviewer = u.ID
			s.ReviewPending = &next
		case "reviewPolicyActivate":
			if next.Reviewer == "" || next.Reviewer == u.ID {
				return nil, denied
			}
			if !next.Rules.valid() {
				return nil, invalid
			}
			s.ReviewPrevious = &active
			s.ReviewActive = &next
			s.ReviewPending = nil
		default:
			return nil, denied
		}
	}
	return M{"id": next.ID, "policy": M{"base": active.ID, "digest": digest(next.Rules), "author": next.Author, "reviewer": next.Reviewer}}, nil
}
