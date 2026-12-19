package pilot

import (
	"context"
	"time"
)

type reviewPair struct {
	Risk     string       `json:"risk"`
	Target   string       `json:"target"`
	System   string       `json:"system"`
	Tool     string       `json:"tool"`
	Selected int          `json:"selected"`
	Canary   int          `json:"canary"`
	Writes   int          `json:"writes"`
	Remote   bool         `json:"remote"`
	Diff     changeReport `json:"diff"`
}

// Preview a single snapshot. Refusal checks selection and scope even when a
// stale route blocks approval. No upstream fetch or quarantine on preview.
func (a *App) reviewImpact(ctx context.Context, u Actor, c Command) (M, error) {
	if u.Role != "reviewer" {
		return nil, denied
	}
	s, e := a.state(ctx)
	if e != nil {
		return nil, unavailable
	}
	if s.Version != c.Version {
		return nil, conflict
	}
	now := time.Now()
	c.Action, c.Reason = "batchRefuse", "preview"
	dry := s
	if _, e = a.apply(&dry, u, c, now); e != nil {
		return nil, e
	}
	plan := a.decision(&s, c.IDs, now)
	c.Action = "batchReapprove"
	c.RiskAccepted = true
	c.ReviewSelection = plan.Selection
	dry = s
	_, approvalErr := a.apply(&dry, u, c, now)
	rules := a.effectiveRules(&s).Rules
	pairs := []*reviewPair{}
	index := map[[2]string]*reviewPair{}
	instances := map[string]bool{}
	accounts := map[[2]string]bool{}
	for _, id := range c.IDs {
		g := s.Grants[id]
		prior := s.Grants[g.ReviewOf]
		base, next := s.Releases[prior.Release], s.Releases[g.Release]
		if base.Contract == nil || base.System != next.System || base.key() != next.key() {
			return nil, denied
		}
		key := [2]string{base.ID, next.ID}
		pair := index[key]
		if pair == nil {
			report := assess(s, base, next.Contract, "candidate")
			pair = &reviewPair{Target: next.ID, System: next.System, Tool: next.key(), Remote: next.Remote != "", Diff: report}
			index[key] = pair
			pairs = append(pairs, pair)
		}
		pair.Risk = stronger(pair.Risk, rules.classify(next.System, pair.Diff.Risk, next.Operation == "submit" && g.Action != "discover", g.Delegate != "", s.Canaries[next.key()][g.Instance] == next.ID, next.Remote != ""))
		pair.Selected++
		if s.Canaries[next.key()][g.Instance] == next.ID {
			pair.Canary++
		}
		if next.Operation == "submit" && g.Action != "discover" {
			pair.Writes++
		}
		instances[g.Instance] = true
		accounts[[2]string{next.System, g.Account}] = true
	}
	return M{"decision": plan, "version": s.Version, "selected": len(c.IDs), "instances": len(instances), "accounts": len(accounts), "pairs": pairs, "localApprovalAllowed": approvalErr == nil}, nil
}
