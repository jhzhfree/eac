package pilot

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
)

type fieldChange struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Risk   string `json:"risk"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}
type exposure struct {
	Active    bool `json:"active"`
	Canary    int  `json:"canary"`
	Grants    int  `json:"grants"`
	Pending   int  `json:"pending"`
	Instances int  `json:"instances"`
	Accounts  int  `json:"accounts"`
	OpenCalls *int `json:"openCalls,omitempty"`
}
type changeReport struct {
	Reason   string        `json:"reason"`
	Risk     string        `json:"risk"`
	Base     string        `json:"base"`
	Observed string        `json:"observed,omitempty"`
	At       time.Time     `json:"at"`
	Total    int           `json:"total"`
	Changes  []fieldChange `json:"changes"`
	Impact   exposure      `json:"impact"`
}

func assess(s State, r Release, next *contract.Spec, reason string) changeReport {
	report := changeReport{Reason: reason, Base: r.ID, At: time.Now().UTC(), Risk: "unchanged", Changes: []fieldChange{}}
	impact := &report.Impact
	impact.Active = s.Active[r.key()] == r.ID
	for _, id := range s.Canaries[r.key()] {
		if id == r.ID {
			impact.Canary++
		}
	}
	instances, accounts := map[string]bool{}, map[string]bool{}
	for _, g := range s.Grants {
		if g.Release != r.ID || g.Deny || g.Expires <= report.At.Unix() {
			continue
		}
		switch g.Status {
		case "pending":
			impact.Pending++
		case "approved":
			impact.Grants++
			instances[g.Instance] = true
			accounts[g.Account] = true
		}
	}
	impact.Instances = len(instances)
	impact.Accounts = len(accounts)
	if next == nil {
		report.Risk = "unknown"
		if reason == "operationRemoved" {
			report.Risk = "breaking"
		}
		return report
	}
	report.Observed = digest(next)
	report.walk("", tree(r.Contract), tree(next))
	return report
}

// Compare the normalized contract, including nested arrays and choice branches.
// Required field order has no semantic meaning. Never echo examples, constants,
// defaults, literal mappings or raw documents in the audit log.
func tree(spec *contract.Spec) any {
	raw, _ := json.Marshal(spec)
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}
func (c *changeReport) walk(path string, old, next any) {
	if reflect.DeepEqual(old, next) {
		return
	}
	a, oa := old.(map[string]any)
	b, ob := next.(map[string]any)
	if oa && ob {
		keys := maps.Clone(a)
		maps.Copy(keys, b)
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			c.walk(path+"/"+key, a[key], b[key])
		}
		return
	}
	x, ox := old.([]any)
	y, oy := next.([]any)
	if ox || oy {
		if strings.HasSuffix(path, "/required") {
			fields := func(v []any) map[string]any {
				m := map[string]any{}
				for _, k := range v {
					m[k.(string)] = true
				}
				return m
			}
			c.walk(path, fields(x), fields(y))
			return
		}
		for i := 0; i < max(len(x), len(y)); i++ {
			var left, right any
			if i < len(x) {
				left = x[i]
			}
			if i < len(y) {
				right = y[i]
			}
			c.walk(path+"/"+strconv.Itoa(i), left, right)
		}
		return
	}
	change := fieldChange{Path: path, Kind: "modified", Risk: "breaking"}
	if old == nil {
		change.Kind = "added"
	} else if next == nil {
		change.Kind = "removed"
	}
	input := strings.HasPrefix(path, "/inputs/")
	if old == nil && strings.Count(path, "/") == 2 && ob {
		if input && b["required"] != true && b["constant"] == nil && b["default"] == nil {
			change.Risk = "additive"
		}
		if !input {
			change.Risk = "review"
		}
	}
	if strings.Contains(path, "/properties/") && old == nil && ob {
		change.Risk = "review"
	}
	_, beforeFlag := old.(bool)
	_, afterFlag := next.(bool)
	if (beforeFlag || afterFlag) && (strings.HasSuffix(path, "/required") || strings.Contains(path, "/required/")) {
		if input && next == nil || !input && old == nil {
			change.Risk = "additive"
		}
	}
	if !oa && !ob && !beforeFlag && !afterFlag && (strings.HasSuffix(path, "/default") || strings.HasSuffix(path, "/constant") || strings.HasSuffix(path, "/description")) {
		change.Risk = "review"
	}
	safe := func(v any) string {
		if v == nil {
			return ""
		}
		if m, ok := v.(map[string]any); ok {
			v = m["type"]
		}
		if flag, ok := v.(bool); ok {
			return strconv.FormatBool(flag)
		}
		if str, ok := v.(string); ok && (strings.HasSuffix(path, "/type") || path == "/method" || strings.HasSuffix(path, "/in") || oa || ob) {
			return str
		}
		return ""
	}
	change.Before, change.After = safe(old), safe(next)
	rank := map[string]int{"unchanged": 0, "additive": 1, "review": 2, "breaking": 3}
	if rank[change.Risk] > rank[c.Risk] {
		c.Risk = change.Risk
	}
	c.Total++
	if len(c.Changes) < 64 {
		c.Changes = append(c.Changes, change)
	}
}
