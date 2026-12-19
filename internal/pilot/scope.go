package pilot

import "strings"

// Optional role@system mappings are confined to an explicitly assigned system.
// Global identities, audit feeds and service-wide switches stay tenant-wide.
func (a *App) scope(u Actor) string {
	if u.Role == "enroll" {
		return ""
	}
	mapping := a.Users[u.ID]
	if qualified, ok := a.Users[a.Issuer+"#"+u.ID]; ok {
		mapping = qualified
	}
	_, scope, _ := strings.Cut(mapping, "@")
	return scope
}
func (a *App) allowed(s *State, u Actor, c Command) bool {
	scope := a.scope(u)
	if scope == "" {
		return true
	}
	switch c.Action {
	case "system":
		return c.System.Code == scope
	case "candidate":
		return c.Manifest.System == scope
	case "batchReapprove", "batchRefuse":
		if c.Targets == nil {
			return s.Releases[c.ID].System == scope
		}
		for _, rev := range c.Targets {
			if s.Releases[rev].System != scope {
				return false
			}
		}
		return true
	case "approve", "reject", "activate", "canary":
		return s.Releases[c.ID].System == scope
	case "delegate", "subscribe":
		return s.Releases[c.Grant.Release].System == scope
	case "grant", "reapprove", "refuse", "revoke", "withdraw":
		return s.Releases[s.Grants[c.ID].Release].System == scope
	case "accountStage", "accountApprove", "accountReject":
		return strings.HasPrefix(c.ID, accountKey(scope, ""))
	case "block", "unblock":
		return c.ID == "system/"+scope || strings.HasPrefix(c.ID, accountKey(scope, ""))
	}
	return false
}
func (a *App) filter(s *State, u Actor) {
	scope := a.scope(u)
	if scope == "" {
		return
	}
	for id, b := range s.Online {
		if b.System != scope {
			delete(s.Online, id)
		}
	}
	for id, v := range s.PendingAccounts {
		if v.Binding.System != scope {
			delete(s.PendingAccounts, id)
		}
	}
	for k := range s.Systems {
		if k != scope {
			delete(s.Systems, k)
		}
	}
	for k, r := range s.Releases {
		if r.System != scope {
			delete(s.Releases, k)
			delete(s.Drifts, k)
		}
	}
	for k, id := range s.Active {
		if s.Releases[id].System != scope {
			delete(s.Active, k)
			delete(s.Canaries, k)
		}
	}
	for k, g := range s.Grants {
		if s.Releases[g.Release].System != scope {
			delete(s.Grants, k)
		}
	}
	for k := range s.Blocked {
		if !strings.HasPrefix(k, accountKey(scope, "")) && k != "system/"+scope && !strings.HasPrefix(k, "device/") {
			if _, ok := s.Active[strings.TrimPrefix(k, "tool/")]; !ok && !strings.HasPrefix(k, "service/") {
				delete(s.Blocked, k)
			}
		}
	}
}
