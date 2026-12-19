package pilot

import (
	"bytes"
	"io"
	"os"
	"path/filepath"

	"github.com/jhzhfree/eac/internal/contract"
)

type reviewRules struct {
	Minimum     string            `json:"minimum"`
	Additive    string            `json:"additive"`
	Canary      string            `json:"canary"`
	Remote      string            `json:"remote"`
	DualFrom    string            `json:"dualFrom"`
	VoteMinutes int               `json:"voteMinutes"`
	Systems     map[string]string `json:"systems"`
}

func (a *App) rules() reviewRules {
	if a.reviewRules.VoteMinutes == 0 {
		return reviewRules{Minimum: "low", Additive: "low", Canary: "medium", Remote: "medium", DualFrom: "high", VoteMinutes: 30}
	}
	return a.reviewRules
}

func grade(v string) bool { return v == "low" || v == "medium" || v == "high" }

// LoadReviewPolicy reads immutable startup configuration. Configured floors
// can only raise the risk derived from contract and grant semantics.
func (a *App) LoadReviewPolicy(path string) error {
	if !filepath.IsAbs(path) {
		return invalid
	}
	f, e := os.Open(path)
	if e != nil {
		return invalid
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return invalid
	}
	raw, e := io.ReadAll(io.LimitReader(f, 65537))
	var p reviewRules
	if e != nil || len(raw) > 65536 || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &p) != nil {
		return invalid
	}
	if !p.valid() {
		return invalid
	}
	a.reviewRules = p
	return nil
}
func (p reviewRules) valid() bool {
	if !grade(p.Minimum) || !grade(p.Additive) || !grade(p.Canary) || p.Canary == "low" || !grade(p.Remote) || p.Remote == "low" || !grade(p.DualFrom) || p.VoteMinutes < 1 || p.VoteMinutes > 30 || p.Systems == nil {
		return false
	}
	for system, floor := range p.Systems {
		if !valid(system) || !grade(floor) {
			return false
		}
	}
	return true
}

func (p reviewRules) classify(system, diff string, write, delegated, canary, remote bool) string {
	level := stronger(reviewLevel(diff, write, delegated, canary, remote), p.Minimum)
	if diff == "additive" {
		level = stronger(level, p.Additive)
	}
	if canary {
		level = stronger(level, p.Canary)
	}
	if remote {
		level = stronger(level, p.Remote)
	}
	return stronger(level, p.Systems[system])
}
