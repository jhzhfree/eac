package pilot

import (
	"bytes"
	"context"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
)

// AccountBinding contains only metadata. The version pins the complete
// provider document, including its target, to prevent in-place substitution.
type AccountBinding struct {
	System     string `json:"system"`
	Name       string `json:"name"`
	Project    string `json:"project"`
	Auth       string `json:"auth"`
	Write      bool   `json:"write"`
	Version    string `json:"version"`
	AutoRotate bool   `json:"autoRotate,omitempty"`
}
type accountRequest struct {
	Expires   int64          `json:"expires"`
	Binding   AccountBinding `json:"binding"`
	Author    string         `json:"author"`
	Connector string         `json:"connector"`
}

var keyVersion = regexp.MustCompile("^[0-9a-f]{64}$")

func (b AccountBinding) valid() bool {
	return (!b.AutoRotate || baoVersion.MatchString(b.Version)) && valid(b.System, b.Name, b.Project) && (keyVersion.MatchString(b.Version) || baoVersion.MatchString(b.Version) || dynamicVersion.MatchString(b.Version)) && (b.Auth == "bearer" || b.Auth == "apiKey")
}
func (p *restProfile) bind(b AccountBinding) *restProfile {
	if p == nil || !b.valid() || b.Write && !p.backend.Writes {
		return nil
	}
	if old, exists := p.members[b.Name]; exists && (old.Disabled || old.Auth != b.Auth || old.Project != b.Project || old.writes() != b.Write) {
		return nil
	}
	member := *p
	member.secret = ""
	member.binding = &b
	member.Account, member.Project, member.Auth, member.ReadOnly, member.Disabled = b.Name, b.Project, b.Auth, !b.Write, false
	return &member
}
func (a *App) member(s State, sys, name string) *restProfile {
	p := a.rest[sys]
	if b, ok := s.Online[accountKey(sys, name)]; ok {
		if b.System != sys || b.Name != name {
			return nil
		}
		return p.bind(b)
	}
	return p.member(name)
}
func (a *App) members(s State, sys string) map[string]*restProfile {
	all := map[string]*restProfile{}
	for name, m := range a.rest[sys].members {
		all[name] = m
	}
	for _, b := range s.Online {
		if b.System == sys {
			delete(all, b.Name)
			if m := a.member(s, sys, b.Name); m != nil {
				all[b.Name] = m
			}
		}
	}
	return all
}

// Resolve only on the executing host. Never cache an open file or fall back
// to a static credential after an online version has been activated.
func (a *App) resolve(ctx context.Context, p *restProfile) (*restProfile, error) {
	if p == nil || p.backend.Zone != a.Backend.Zone {
		return nil, denied
	}
	b := p.binding
	if b == nil {
		return p, nil
	}
	if !b.valid() {
		return nil, denied
	}
	if !keyVersion.MatchString(b.Version) {
		if a.bao == nil {
			return nil, denied
		}
		if dynamicVersion.MatchString(b.Version) {
			return a.bao.issue(ctx, p)
		}
		member, _, err := a.bao.kv(ctx, p, false)
		return member, err
	}
	if a.CredentialDir == "" {
		return nil, denied
	}
	root, e := os.OpenRoot(a.CredentialDir)
	if e != nil {
		return nil, denied
	}
	defer root.Close()
	f, e := root.Open(b.System + "/" + b.Name + "/" + b.Version + ".json")
	if e != nil {
		return nil, denied
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil || !stat.Mode().IsRegular() || stat.Size() > 8192 {
		return nil, denied
	}
	raw, e := io.ReadAll(io.LimitReader(f, 8193))
	var file credentialDocument
	if e != nil || len(raw) > 8192 || iam.Hash(string(raw)) != b.Version || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &file) != nil {
		return nil, denied
	}
	return p.withCredential(file)
}
func (a *App) accountChange(s *State, u Actor, c Command, now time.Time) error {
	id := c.ID
	req, exists := s.PendingAccounts[id]
	if c.Action != "accountStage" {
		if !exists || req.Author == u.ID {
			return denied
		}
		if c.Action == "accountApprove" {
			b := req.Binding
			if req.Expires <= now.Unix() || c.probed != digest(req) || s.Blocked[id] || a.rest[b.System] == nil || req.Connector != a.rest[b.System].fingerprint() {
				return denied
			}
			if s.Online == nil {
				s.Online = map[string]AccountBinding{}
			}
			if s.Retired == nil {
				s.Retired = map[string][]string{}
			}
			if prev, ok := s.Online[id]; ok && prev.Version != b.Version {
				s.Retired[id] = append(s.Retired[id], prev.Version)
			}
			s.Online[id] = b
		}
		delete(s.PendingAccounts, id)
		return nil
	}
	b := c.Binding
	p := a.rest[b.System]
	member := p.bind(b)
	if exists || id != accountKey(b.System, b.Name) || member == nil || s.Blocked[id] || b.Write && !member.writes() {
		return invalid
	}
	x := s.Systems[b.System]
	if x.Code == "" || x.Zone != p.backend.Zone || x.Environment != p.backend.Environment {
		return denied
	}
	if _, ok := a.Accounts[b.Name]; ok {
		return denied
	}
	for sys, other := range a.rest {
		if sys != b.System && other.members[b.Name] != nil {
			return denied
		}
	}
	names := map[string]bool{b.Name: true}
	for name := range p.members {
		names[name] = true
	}
	for key, m := range s.Online {
		if m.Name == b.Name && key != id {
			return denied
		}
		if m.System == b.System {
			names[m.Name] = true
		}
	}
	for _, pending := range s.PendingAccounts {
		m := pending.Binding
		if m.Name == b.Name {
			return conflict
		}
		if m.System == b.System {
			names[m.Name] = true
		}
	}
	if len(names) > 32 || slices.Contains(s.Retired[id], b.Version) {
		return conflict
	}
	if n := kvNumber(b.Version); n > 0 {
		for _, prior := range s.Retired[id] {
			if kvNumber(prior) >= n {
				return conflict
			}
		}
	}
	if old, ok := s.Online[id]; ok {
		if old.Version == b.Version && old.AutoRotate == b.AutoRotate || kvNumber(b.Version) > 0 && kvNumber(b.Version) < kvNumber(old.Version) {
			return conflict
		}
		old.Version = b.Version
		old.AutoRotate = b.AutoRotate
		if old != b {
			return denied
		}
	}
	if s.PendingAccounts == nil {
		s.PendingAccounts = map[string]accountRequest{}
	}
	s.PendingAccounts[id] = accountRequest{Binding: b, Author: u.ID, Connector: p.fingerprint(), Expires: now.Add(24 * time.Hour).Unix()}
	return nil
}

// Probe before taking the control row lock. Both the state version and the
// exact candidate are checked again in the committing transaction.
func (a *App) probeChange(ctx context.Context, u Actor, c *Command) error {
	if u.Role != "reviewer" || strings.TrimSpace(c.Reason) == "" {
		return denied
	}
	s, e := a.state(ctx)
	if e != nil {
		return unavailable
	}
	if c.Version != s.Version {
		return conflict
	}
	req, ok := s.PendingAccounts[c.ID]
	if !ok || req.Expires <= time.Now().Unix() || req.Author == u.ID || !a.allowed(&s, u, *c) {
		return denied
	}
	b := req.Binding
	p := a.rest[b.System]
	if p == nil || p.fingerprint() != req.Connector || p.bind(b) == nil {
		return denied
	}
	if err := a.accountProbe(ctx, b.System, p.bind(b)); err != nil {
		return err
	}
	c.probed = digest(req)
	return nil
}
