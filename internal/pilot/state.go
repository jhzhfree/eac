// Package pilot coordinates a single enterprise's reviewed ITSM profile.
package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/jhzhfree/eac/internal/zone"
	"github.com/redis/go-redis/v9"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

type Actor struct{ ID, Role string }
type System struct{ Code, Name, Owner, Category, Environment, Zone string }
type Device struct {
	RequireProof                                               bool   `json:",omitempty"`
	OctopEmployeeID                                            int64  `json:"octopEmployeeId,omitempty"`
	OctopService                                               string `json:"octopService,omitempty"`
	QwenPawEmployeeID                                          string `json:"qwenpawEmployeeId,omitempty"`
	Agent, App, Platform, Organization, Owner, Client, Subject string
	Credential                                                 iam.Credential
}
type Manifest struct {
	MCP                                                *contract.Shape `json:"mcp,omitempty"`
	Remote                                             string          `json:"remote,omitempty"`
	OriginPin                                          string          `json:"originPin,omitempty"`
	Replaces                                           string          `json:"replaces,omitempty"`
	Contract                                           *contract.Spec  `json:"contract,omitempty"`
	System, Service, Tool, Description, Operation, Tag string
	Source                                             string `json:"source,omitempty"`
	Pin                                                string `json:"pin,omitempty"`
}
type Release struct {
	Manifest
	ID, Author, Status string
}
type Grant struct {
	Instance, Release, Account, Delegate, Action string
	Expires                                      int64
	Deny                                         bool
}
type Subscription struct {
	Vote     *reviewVote `json:"reviewVote,omitempty"`
	ReviewOf string      `json:"reviewOf,omitempty"`
	Grant
	Author, Status string
}
type State struct {
	ReviewActive    *ruleRevision             `json:"reviewActive,omitempty"`
	ReviewPending   *ruleRevision             `json:"reviewPending,omitempty"`
	ReviewPrevious  *ruleRevision             `json:"reviewPrevious,omitempty"`
	Drifts          map[string]changeReport   `json:"drifts,omitempty"`
	Online          map[string]AccountBinding `json:"online,omitempty"`
	PendingAccounts map[string]accountRequest `json:"pendingAccounts,omitempty"`
	Retired         map[string][]string       `json:"retired,omitempty"`
	grantIndex      map[string]map[string]Subscription
	evaluator       PolicyEvaluator
	PolicyID        string
	Policies        map[string]PolicyVersion
	Version         int
	Systems         map[string]System
	Devices         map[string]Device
	Releases        map[string]Release
	Canaries        map[string]map[string]string `json:"canaries,omitempty"`
	Active          map[string]string
	Grants          map[string]Subscription
	Blocked         map[string]bool
}
type Command struct {
	ReviewRules                                      *reviewRules      `json:"reviewRules,omitempty"`
	ReviewSelection                                  string            `json:"reviewSelection,omitempty"`
	RiskAccepted                                     bool              `json:"riskAccepted,omitempty"`
	Targets                                          map[string]string `json:"targets,omitempty"`
	IDs                                              []string          `json:"ids,omitempty"`
	imported                                         bool
	Binding                                          AccountBinding
	probed                                           string
	Policy                                           Policy
	Organization                                     string
	Action, ID, Reason, PublicKey, Proof, Invitation string
	Version                                          int
	System                                           System
	Device                                           Device
	Manifest                                         Manifest
	Grant                                            Grant
}
type App struct {
	MetricsTokenFile                                string
	manager                                         *alertClient
	reviewRules                                     reviewRules
	channels                                        map[string]*deliveryChannel
	documents                                       map[string]*documentSource
	bao                                             *baoClient
	CredentialDir                                   string
	rest                                            map[string]*restProfile
	snapshot                                        atomic.Pointer[snapshot]
	pendingRead                                     atomic.Pointer[snapshotRead]
	Strict                                          bool
	Epoch, PreviousKey                              string
	Hub                                             *zone.Hub
	sources                                         map[string]*Source
	Evaluator                                       PolicyEvaluator
	Transport                                       Connector
	OAuth                                           OAuthProfile
	providerTransport                               http.RoundTripper
	StorageKey                                      string
	auth                                            auth
	octopJira, octopOA, qwenPawJira, qwenPawOA      *workloadAuth
	qwenPawGitLab                                   *workloadAuth
	qwenPawGitLabTest                               *workloadAuth
	qwenPawGitLabChange                             *workloadAuth
	slots                                           slots
	DB                                              *pgxpool.Pool
	Cache                                           *redis.Client
	Accounts                                        map[string]ticket.Account
	Operators                                       map[string]Actor
	Users                                           map[string]string
	Issuer, Origin, WebSecret, IDP, Audience, Scope string
	Backend                                         *Backend
}

const Schema = `CREATE TABLE IF NOT EXISTS control(id integer PRIMARY KEY CHECK(id=1),data jsonb NOT NULL);
INSERT INTO control(id,data) VALUES(1,'{"Systems":{},"Devices":{},"Releases":{},"Active":{},"Grants":{},"Blocked":{}}') ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS events(seq bigserial PRIMARY KEY,at timestamptz default now(),actor text,action text,target text,detail jsonb);
CREATE TABLE IF NOT EXISTS calls(id text PRIMARY KEY,started timestamptz default now(),instance text,tool text,revision text,grant_id text,request_key text,digest text,status text,receipt bigint,unique(instance,tool,request_key));`

type M = map[string]any

func digest(v any) string { b, _ := json.Marshal(v); return iam.Hash(string(b)) }

var invalid = errors.New("INVALID_ARGUMENT")
var denied = errors.New("ACCESS_DENIED")
var conflict = errors.New("VERSION_CONFLICT")
var unavailable = errors.New("UNAVAILABLE")
var unauthorized = errors.New("INVALID_CREDENTIAL")
var limited = errors.New("QUOTA_EXCEEDED")

func valid(ss ...string) bool {
	for _, s := range ss {
		if !ticket.Code.MatchString(s) {
			return false
		}
	}
	return true
}
func (m Manifest) key() string { return m.Service + "/" + m.Tool }
func (d Device) ready() bool {
	return d.OctopEmployeeID > 0 || d.QwenPawEmployeeID != "" || d.Credential.PublicKey != "" && d.Credential.Challenge == "" && d.Credential.KeyHash != ""
}
func (d Device) externalWorkload() bool {
	return d.OctopEmployeeID != 0 || d.QwenPawEmployeeID != ""
}
func (d Device) employeeApproval() bool {
	return d.QwenPawEmployeeID != "" || d.OctopEmployeeID > 0 && d.octopService() == "oa"
}
func (d Device) octopService() string {
	if d.OctopService == "" {
		return "jira"
	}
	return d.OctopService
}
func (s State) route(key, instance string) string {
	if rev := s.Canaries[key][instance]; rev != "" {
		return rev
	}
	return s.Active[key]
}
func (s State) live(r Release, instance string) bool {
	return r.Status == "approved" && s.route(r.key(), instance) == r.ID && !s.Blocked["system/"+r.System] && !s.Blocked["service/"+r.Service] && !s.Blocked["tool/"+r.key()]
}
func (s State) permit(id, key, action, delegate string, now int64) (Release, string, Grant, bool) {
	r := s.Releases[s.route(key, id)]
	if !s.Devices[id].ready() || s.Blocked["device/"+id] || !s.live(r, id) {
		return Release{}, "", Grant{}, false
	}
	found := ""
	grants := s.Grants
	if s.grantIndex != nil {
		grants = s.grantIndex[r.ID]
	}
	for k, v := range grants {
		if v.Status != "approved" || v.Instance != id || v.Release != r.ID || v.Expires <= now || v.Delegate != delegate || v.Action != "both" && v.Action != action {
			continue
		}
		if v.Deny {
			return Release{}, "", Grant{}, false
		}
		if found != "" && s.Grants[found].Account != v.Account {
			return Release{}, "", Grant{}, false
		}
		if found == "" || k < found {
			found = k
		}
	}
	g := s.Grants[found].Grant
	if r.Contract != nil && s.Blocked[accountKey(r.System, g.Account)] {
		return Release{}, "", Grant{}, false
	}
	return r, found, g, found != "" && s.policyAllows(s.Devices[id], r, g)
}
func (a *App) state(ctx context.Context) (s State, e error) {
	e = a.DB.QueryRow(ctx, "SELECT data FROM control WHERE id=1").Scan(&s)
	s.evaluator = a.Evaluator
	return
}
func (a *App) change(ctx context.Context, actor Actor, c Command) (M, error) {
	if c.Action == "candidate" {
		if c.Manifest.MCP != nil {
			return nil, invalid
		}
		if f := a.sources[c.Manifest.Source]; f != nil && f.Projection != nil {
			if actor.Role != "author" || a.scope(actor) != "" || c.Manifest.System != f.System {
				return nil, denied
			}
			obs, err := f.inspect(ctx)
			if err != nil {
				return nil, err
			}
			if c.Manifest.Pin != obs["pin"] {
				return nil, conflict
			}
			c.Manifest.MCP = obs["mcp"].(*contract.Shape)
		}
	}
	if c.Action == "accountApprove" {
		if err := a.probeChange(ctx, actor, &c); err != nil {
			return nil, err
		}
	}
	tx, e := a.DB.Begin(ctx)
	if e != nil {
		return nil, unavailable
	}
	defer tx.Rollback(ctx)
	var s State
	if tx.QueryRow(ctx, "SELECT data FROM control WHERE id=1 FOR UPDATE").Scan(&s) != nil {
		return nil, unavailable
	}
	if actor.Role != "enroll" && s.Version != c.Version {
		return nil, conflict
	}
	s.evaluator = a.Evaluator
	before := digest(s)
	pending := s.PendingAccounts[c.ID]
	oldBinding := s.Online[c.ID]
	now := time.Now()
	routes := captureRoutes(s, c)
	result, e := a.apply(&s, actor, c, now)
	if e != nil {
		return nil, e
	}
	if routes != nil {
		count, err := a.transition(ctx, tx, &s, c, routes, now)
		if err != nil {
			return nil, err
		}
		result["reapprovals"] = count
	}
	s.Version++
	if _, e = tx.Exec(ctx, "UPDATE control SET data=$1 WHERE id=1", s); e != nil {
		return nil, unavailable
	}
	detail := M{"before": before, "after": digest(s), "reason": c.Reason, "version": s.Version, "id": result["id"], "instance": result["instance"]}
	if policy, ok := result["policy"]; ok {
		detail["policy"] = policy
		c.ID = result["id"].(string)
	}
	if decision, ok := result["decision"]; ok {
		detail["decision"] = decision
	}
	if routes != nil {
		detail["reapprovals"] = result["reapprovals"]
	}
	if c.Action == "batchReapprove" || c.Action == "batchRefuse" {
		detail["subscriptions"] = c.IDs
		detail["count"] = len(c.IDs)
		if c.Targets != nil {
			detail["targets"] = c.Targets
			c.ID = "batch/" + digest(c.Targets)
		} else {
			detail["revision"] = c.ID
		}
	}
	if sub := s.Grants[c.ID]; sub.ReviewOf != "" {
		detail["reviewOf"] = sub.ReviewOf
		detail["revision"] = sub.Release
	}
	if c.Action == "accountStage" || c.Action == "accountApprove" || c.Action == "accountReject" {
		if c.Action == "accountStage" {
			pending = s.PendingAccounts[c.ID]
		}
		detail["accountVersion"] = pending.Binding.Version
		detail["previousVersion"] = oldBinding.Version
		detail["applicant"] = pending.Author
		detail["connectorRevision"] = pending.Connector
	}
	var seq int64
	if e = tx.QueryRow(ctx, "INSERT INTO events(actor,action,target,detail) VALUES($1,$2,$3,$4) RETURNING seq", actor.ID, c.Action, c.ID, detail).Scan(&seq); e != nil || tx.Commit(ctx) != nil {
		return nil, unavailable
	}
	result["version"] = s.Version
	result["auditId"] = seq
	return result, nil
}

var roles = map[string]string{
	"reviewPolicyDraft": "author", "reviewPolicyApprove": "reviewer", "reviewPolicyReject": "reviewer", "reviewPolicyActivate": "operator",
	"batchReapprove": "reviewer", "batchRefuse": "reviewer",
	"accountStage": "operator", "accountApprove": "reviewer", "accountReject": "reviewer",
	"policyDraft": "author", "policyApprove": "reviewer", "policyActivate": "operator",
	"system": "author", "candidate": "author", "approve": "reviewer", "reject": "reviewer", "activate": "operator", "canary": "operator",
	"invite": "operator", "rotate": "operator", "revokeKey": "operator", "block": "operator", "unblock": "operator",
	"enableQwenPawProof": "operator",
	"start":              "enroll", "finish": "enroll", "subscribe": "author", "delegate": "user", "grant": "reviewer", "reapprove": "reviewer", "refuse": "reviewer", "revoke": "operator", "withdraw": "user",
}

func (a *App) applyOne(s *State, u Actor, c Command, now time.Time) (M, error) {
	if !a.allowed(s, u, c) || roles[c.Action] != u.Role || u.Role == "" {
		return nil, denied
	}
	if len(c.Reason) > 160 || len(c.ID) > 160 || u.Role != "enroll" && strings.TrimSpace(c.Reason) == "" {
		return nil, invalid
	}
	id := c.ID
	d := s.Devices[id]
	r := s.Releases[id]
	g := s.Grants[id]
	out := M{"id": id}
	switch c.Action {
	case "reviewPolicyDraft", "reviewPolicyApprove", "reviewPolicyReject", "reviewPolicyActivate":
		return a.manageRules(s, u, c)
	case "batchReapprove", "batchRefuse":
		return a.batch(s, u, c, now)
	case "accountStage", "accountApprove", "accountReject":
		if err := a.accountChange(s, u, c, now); err != nil {
			return nil, err
		}
	case "policyDraft":
		if s.Policies == nil {
			s.Policies = map[string]PolicyVersion{}
		}
		v := c.Policy
		if v.Environment != a.Backend.Environment || v.MaxRisk != "R0" && v.MaxRisk != "R1" && v.MaxRisk != "R2" {
			return nil, invalid
		}
		k := digest(v)
		if _, ok := s.Policies[k]; ok {
			return nil, conflict
		}
		s.Policies[k] = PolicyVersion{Rule: v, Author: u.ID}
		out["id"] = k
	case "policyApprove", "policyActivate":
		v, ok := s.Policies[id]
		if !ok || id != digest(v.Rule) {
			return nil, invalid
		}
		if c.Action == "policyApprove" {
			if v.Author == u.ID {
				return nil, denied
			}
			v.Approved = true
			s.Policies[id] = v
		} else {
			if !v.Approved {
				return nil, denied
			}
			s.PolicyID = id
		}
	case "system":
		x := c.System
		if !valid(x.Code, x.Zone) || x.Name == "" || x.Owner == "" || x.Category == "" || x.Environment != a.Backend.Environment || !a.validZone(x) {
			return nil, invalid
		}
		if _, ok := s.Systems[x.Code]; ok {
			return nil, conflict
		}
		s.Systems[x.Code] = x
		out["id"] = x.Code
	case "candidate":
		m := c.Manifest
		if m.System == gitLabTestSystem {
			r := Release{Manifest: m}
			if !isGitLabTestPipelineStart(r) && !isGitLabTestPipelineRead(r) {
				return nil, denied
			}
		}
		if m.System == gitLabChangeSystem {
			r := Release{Manifest: m}
			if !isGitLabTestChange(r) && !isGitLabTestSource(r) {
				return nil, denied
			}
		}
		if !c.imported && (m.Remote != "" || m.OriginPin != "" || m.Replaces != "") {
			return nil, denied
		}
		for _, existing := range s.Releases {
			if existing.Service == m.Service && existing.System != m.System {
				return nil, denied
			}
		}
		if !valid(m.Service, m.Tool, m.System) || s.Systems[m.System].Code == "" || m.Description == "" || len(m.Description) > 240 || risk(m.Operation) == "" || m.Operation != "list" && !a.Backend.Writes {
			return nil, invalid
		}
		h := a.revision(m, s.Systems[m.System])
		if h == "" {
			return nil, invalid
		}
		for prior, ok := s.Releases[h]; ok; prior, ok = s.Releases[h] {
			if m.Remote == "" || prior.Status != "quarantined" {
				return nil, conflict
			}
			m.Replaces = h
			h = a.revision(m, s.Systems[m.System])
			if h == "" {
				return nil, invalid
			}
		}
		s.Releases[h] = Release{m, h, u.ID, "pending"}
		out["id"] = h
	case "approve", "reject":
		if r.Status != "pending" || r.Author == u.ID {
			return nil, denied
		}
		r.Status = "approved"
		if c.Action == "reject" {
			r.Status = "rejected"
		}
		s.Releases[id] = r
	case "activate":
		if r.Status != "approved" || !a.current(s, r) {
			return nil, denied
		}
		s.Active[r.key()] = id
		delete(s.Canaries, r.key())
	case "canary":
		instance := c.Grant.Instance
		key := r.key()
		base := s.Releases[s.Active[key]]
		if r.Status != "approved" || base.ID == "" || base.Operation != r.Operation || !a.current(s, r) || !s.Devices[instance].ready() {
			return nil, denied
		}
		if s.Canaries == nil {
			s.Canaries = map[string]map[string]string{}
		}
		if s.Canaries[key] == nil {
			s.Canaries[key] = map[string]string{}
		}
		if id == base.ID {
			delete(s.Canaries[key], instance)
		} else {
			s.Canaries[key][instance] = id
		}
		out["instance"] = instance
	case "invite":
		x := c.Device
		if !valid(id, x.Agent, x.Platform, x.App, x.Organization) || x.Owner == "" || d.App != "" || (x.Client == "") != (x.Subject == "") {
			return nil, invalid
		}
		for _, v := range s.Devices {
			if x.Client != "" && x.Client == v.Client {
				return nil, conflict
			}
		}
		if x.OctopEmployeeID != 0 {
			auth := a.octopAuth(x.octopService())
			if auth == nil || x.OctopEmployeeID < 1 || x.QwenPawEmployeeID != "" || x.Platform != "octop" || x.RequireProof != auth.proofRequired ||
				!octopClient.MatchString(x.Client) || x.Subject != x.Client {
				return nil, invalid
			}
			x.Credential = iam.Credential{}
			s.Devices[id] = x
			return out, nil
		}
		if x.OctopService != "" {
			return nil, invalid
		}
		if x.QwenPawEmployeeID != "" {
			if a.qwenPawJira == nil || x.Platform != "qwenpaw" ||
				!qwenPawClient.MatchString(x.Client) || x.Client != qwenPawClientFor(x.QwenPawEmployeeID) || x.Subject != x.Client {
				return nil, invalid
			}
			x.Credential = iam.Credential{}
			s.Devices[id] = x
			return out, nil
		}
		var invite string
		x.Credential, invite = iam.Invite(now)
		s.Devices[id] = x
		out["invitation"] = invite
	case "enableQwenPawProof":
		if d.QwenPawEmployeeID == "" || s.Blocked["device/"+id] || a.qwenPawOA == nil {
			return nil, denied
		}
		d.RequireProof = true
		s.Devices[id] = d
	case "start", "finish", "rotate", "revokeKey":
		if d.App == "" || d.externalWorkload() || s.Blocked["device/"+id] {
			return nil, denied
		}
		var secret string
		switch c.Action {
		case "start":
			secret = d.Credential.Start(c.Invitation, c.PublicKey, now)
		case "finish":
			secret = d.Credential.Finish(c.Proof, now)
		case "rotate":
			if !d.ready() {
				return nil, denied
			}
			secret = d.Credential.Rotate(now)
		case "revokeKey":
			d.Credential.Expiry = 0
			secret = "revoked"
		}
		if secret == "" {
			return nil, denied
		}
		out["value"] = secret
		s.Devices[id] = d
	case "block", "unblock":
		prefix, value, ok := strings.Cut(id, "/")
		if prefix == "account" {
			sys, name, found := strings.Cut(value, "/")
			if !found || a.member(*s, sys, name) == nil {
				return nil, invalid
			}
		} else if !ok || value == "" || !map[string]bool{"device": true, "system": true, "service": true, "tool": true}[prefix] {
			return nil, invalid
		}
		s.Blocked[id] = c.Action == "block"
	case "delegate", "subscribe":
		if c.Organization != "" {
			if c.Action != "subscribe" || c.Grant.Instance != "" || !valid(c.Organization) {
				return nil, invalid
			}
			// Expand a group to explicitly reviewable instances. Future members inherit nothing.
			group := c.Organization
			c.Organization = ""
			subscriptions := map[string]any{}
			for k, dev := range s.Devices {
				if dev.Organization == group && dev.ready() && !s.Blocked["device/"+k] {
					c.Grant.Instance = k
					member, e := a.apply(s, u, c, now)
					if e != nil {
						return nil, e
					}
					subscriptions[k] = member["id"]
				}
			}
			if len(subscriptions) == 0 {
				return nil, invalid
			}
			return M{"id": subscriptions}, nil
		}
		x := c.Grant
		rel := s.Releases[x.Release]
		account, ok := a.Accounts[x.Account]
		if rel.Contract != nil {
			p := a.member(*s, rel.System, x.Account)
			if p == nil || x.Account != p.Account || s.Blocked[accountKey(rel.System, x.Account)] {
				return nil, denied
			}
			ok = true
			account.Write = p.writes()
		}
		if rel.MCP != nil {
			ok = a.current(s, rel)
			account.Write = ok && a.sources[rel.Source].Approval
		}
		if rel.Source != "" && (a.sources[rel.Source] == nil || x.Account != a.sources[rel.Source].Account) {
			return nil, denied
		}
		device := s.Devices[x.Instance]
		if rel.Operation == "submit" && !device.RequireProof ||
			device.QwenPawEmployeeID != "" && rel.Operation != "list" && !isEmployeeApproval(rel) {
			return nil, denied
		}
		if !ok || !s.Devices[x.Instance].ready() || !s.live(rel, x.Instance) || x.Expires <= now.Unix() || x.Action != "discover" && x.Action != "invoke" && x.Action != "both" || rel.Operation != "list" && !account.Write {
			return nil, invalid
		}
		if c.Action == "delegate" {
			if rel.Operation == "create" || !valid(u.ID) || x.Deny {
				return nil, denied
			}
			x.Delegate = u.ID
		} else if x.Delegate != "" {
			return nil, denied
		}
		sub := iam.ID()
		s.Grants[sub] = Subscription{Grant: x, Author: u.ID, Status: "pending"}
		out["id"] = sub
	case "grant", "reapprove", "refuse", "revoke", "withdraw":
		if g.Author == "" {
			return nil, invalid
		}
		switch c.Action {
		case "reapprove":
			if g.ReviewOf == "" || g.Status != "pending" || g.Author == u.ID || c.Grant.Release != g.Release || !a.canReapprove(s, g, u, now) {
				return nil, denied
			}
			g.Status = "approved"
		case "grant", "refuse":
			if c.Action == "grant" && g.ReviewOf != "" {
				return nil, denied
			}
			if c.Action == "grant" && g.Status == "approved" {
				return out, nil
			}
			if g.Status != "pending" || g.Author == u.ID {
				return nil, denied
			}
			g.Status = "refused"
			if c.Action == "grant" {
				if !s.live(s.Releases[g.Release], g.Instance) || g.Expires <= now.Unix() {
					return nil, denied
				}
				g.Status = "approved"
			}
		case "withdraw":
			if g.Delegate != u.ID {
				return nil, denied
			}
			g.Status = "revoked"
		case "revoke":
			g.Status = "revoked"
		}
		if g.Status != "approved" {
			g.Vote = nil
		}
		s.Grants[id] = g
		if g.Status == "revoked" {
			s.revokeSuccessors(id)
		}
	default:
		return nil, invalid
	}
	return out, nil
}
func (a *App) current(s *State, r Release) bool {
	return r.ID != "" && r.ID == a.revision(r.Manifest, s.Systems[r.System])
}
