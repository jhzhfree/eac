package pilot

import (
	"maps"
	"time"
)

// A vote is only valid for the same order-independent set of grants,
// applicable policy, identity mapping and recovery epoch.
type reviewVote struct {
	Reviewer  string `json:"reviewerHash"`
	Selection string `json:"selection"`
	Until     int64  `json:"until"`
}

type reviewDecision struct {
	Policy      string `json:"policy"`
	VoteMinutes int    `json:"voteMinutes"`
	Risk        string `json:"risk"`
	Required    int    `json:"required"`
	Stage       string `json:"stage"`
	Selection   string `json:"selection"`
	First       string `json:"first,omitempty"`
	Until       int64  `json:"until,omitempty"`
	Accepted    bool   `json:"riskAccepted"`
}

func reviewLevel(diff string, write, delegated, canary, remote bool) string {
	if write || delegated {
		return "high"
	}
	switch diff {
	case "unchanged", "additive":
		if !canary && !remote {
			return "low"
		}
	case "review":
	default:
		return "high"
	}
	return "medium"
}

func stronger(current, next string) string {
	if current == "high" || next == "high" {
		return "high"
	}
	if current == "medium" || next == "medium" {
		return "medium"
	}
	return "low"
}

func (a *App) decision(s *State, ids []string, now time.Time) reviewDecision {
	revision := a.effectiveRules(s)
	rules := revision.Rules
	decision := reviewDecision{Policy: revision.ID, VoteMinutes: rules.VoteMinutes, Risk: "low", Required: 1, Stage: "single"}
	inputs := map[string]any{}
	cache := map[[2]string]string{}
	for _, id := range ids {
		g := s.Grants[id]
		base, next := s.Releases[s.Grants[g.ReviewOf].Release], s.Releases[g.Release]
		pair := [2]string{base.ID, next.ID}
		risk, ok := cache[pair]
		if !ok {
			report := changeReport{Risk: "unchanged"}
			if base.Contract == nil || next.Contract == nil {
				report.Risk = "unknown"
			} else {
				report.walk("", tree(base.Contract), tree(next.Contract))
			}
			risk = report.Risk
			cache[pair] = risk
		}
		level := rules.classify(next.System, risk, next.Operation == "submit" && g.Action != "discover", g.Delegate != "", s.Canaries[next.key()][g.Instance] == next.ID, next.Remote != "")
		decision.Risk = stronger(decision.Risk, level)
		inputs[id] = []any{g.Grant, g.Author, g.ReviewOf, base.ID, level}
	}
	decision.Selection = digest([]any{"review-v2", decision.Policy, inputs, s.PolicyID, a.Issuer, a.Epoch, a.Users})
	if stronger(decision.Risk, rules.DualFrom) != decision.Risk {
		return decision
	}
	decision.Required = 2
	decision.Stage = "first"
	var first *reviewVote
	for _, id := range ids {
		v := s.Grants[id].Vote
		if v == nil || v.Until <= now.Unix() || v.Selection != decision.Selection || first != nil && *v != *first {
			return decision
		}
		first = v
	}
	if first == nil {
		return decision
	}
	decision.Stage = "second"
	decision.First = first.Reviewer
	decision.Until = first.Until
	return decision
}

// Evaluate every grant and conflict before recording even the first vote.
// A mixed batch uses its highest risk. No subset is enabled on the first vote.
func (a *App) apply(s *State, u Actor, c Command, now time.Time) (M, error) {
	if c.Action != "reapprove" && c.Action != "batchReapprove" {
		return a.applyOne(s, u, c, now)
	}
	dry := *s
	ids := c.IDs
	if c.Action == "reapprove" {
		ids = []string{c.ID}
		dry.Grants = maps.Clone(s.Grants)
	}
	out, e := a.applyOne(&dry, u, c, now)
	if e != nil {
		return nil, e
	}
	plan := a.decision(s, ids, now)
	if (s.ReviewActive != nil || a.reviewRules.VoteMinutes != 0 || c.ReviewSelection != "") && c.ReviewSelection != plan.Selection {
		return nil, conflict
	}
	plan.Accepted = c.RiskAccepted
	if plan.Risk == "medium" && !c.RiskAccepted {
		return nil, denied
	}
	var vote *reviewVote
	switch plan.Stage {
	case "first":
		plan.Until = now.Add(time.Duration(plan.VoteMinutes) * time.Minute).Unix()
		plan.First = digest(u.ID)
		vote = &reviewVote{Reviewer: plan.First, Until: plan.Until, Selection: plan.Selection}
	case "second":
		if plan.First == digest(u.ID) {
			return nil, denied
		}
	}
	for _, id := range ids {
		g := dry.Grants[id]
		if vote != nil {
			g.Status = "pending"
		}
		g.Vote = vote
		dry.Grants[id] = g
	}
	s.Grants = dry.Grants
	out["decision"] = plan
	return out, nil
}
