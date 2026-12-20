package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

func write(w http.ResponseWriter, status int, x any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(x)
}
func fail(w http.ResponseWriter, e error) {
	status := map[error]int{invalid: 400, denied: 403, unauthorized: 401, conflict: 409, mismatch: 409, limited: 429, downstream: 502, business: 422}[e]
	if status == 0 {
		status = 503
		e = unavailable
	}
	if status == 429 {
		w.Header().Set("Retry-After", "1")
	}
	if status == 401 {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	write(w, status, M{"code": e.Error(), "traceId": w.Header().Get("X-Trace-Id")})
}
func decode(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}

const toolCallPattern = "POST /v1/call/{service}/{tool}"

func (a *App) Handler(static string) http.Handler {
	a.initAuth()
	mux := http.NewServeMux()
	for _, path := range []string{"GET /admin/v1/connections", "POST /admin/v1/connections/authorize", "GET /admin/v1/connections/callback", "POST /admin/v1/connections/revoke"} {
		mux.HandleFunc(path, a.connection)
	}
	mux.HandleFunc("GET /auth/login", a.login)
	mux.HandleFunc("GET /auth/callback", a.login)
	mux.HandleFunc("POST /auth/logout", a.login)
	mux.HandleFunc("GET /metrics", a.metrics)
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) { write(w, 200, M{"live": true}) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if !a.available(r.Context()) || a.DB.Ping(r.Context()) != nil || a.Cache.Ping(r.Context()).Err() != nil {
			fail(w, unavailable)
			return
		}
		write(w, 200, M{"ready": true})
	})
	for _, path := range []string{"GET /admin/v1/silences", "POST /admin/v1/silences", "POST /admin/v1/review-impact", "POST /admin/v1/federations", "POST /admin/v1/imports/operations", "POST /admin/v1/imports", "POST /admin/v1/sandbox", "POST /admin/v1/preview", "GET /admin/v1/deliveries", "POST /admin/v1/deliveries", "POST /admin/v1/deliveries/resolve", "POST /admin/v1/deliveries/resolve-batch", "GET /admin/v1/notifications", "POST /admin/v1/notifications", "GET /admin/v1/workers", "GET /admin/v1/lease-health", "GET /admin/v1/alerts", "GET /admin/v1/jobs", "POST /admin/v1/decisions", "GET /admin/v1/state", "POST /admin/v1/validate", "GET /admin/v1/events", "POST /admin/v1/commands", "POST /admin/v1/probe", "POST /enroll"} {
		mux.HandleFunc(path, a.admin)
	}
	for _, path := range []string{"GET /v1/catalog/{service}", toolCallPattern, "GET /v1/results/{id}", "GET /v1/status/{id}", "POST /mcp/{service}", qwenPawMCP} {
		mux.HandleFunc(path, a.runtime)
	}
	mux.HandleFunc("GET /mcp/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(405) })
	mux.Handle("GET /", http.FileServer(http.Dir(static)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Trace-Id", iam.ID())
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.Header.Get("X-Tenant") != "" || r.Header.Get("X-Tenant-Id") != "" || r.URL.Query().Has("tenant") {
			a.reject(w, r, "anonymous", denied)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != a.Origin {
			fail(w, denied)
			return
		}
		if r.Method == "POST" && strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]) != "application/json" {
			fail(w, invalid)
			return
		}
		limit := int64(32768)
		if r.URL.Path == "/admin/v1/imports" || r.URL.Path == "/admin/v1/imports/operations" {
			limit = 192 << 10
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if a.Strict && r.URL.Path != "/livez" && r.URL.Path != "/readyz" && r.URL.Path != "/metrics" {
			// The tool handler always checks the epoch and readiness in its first
			// snapshot query before authentication. Match the exact registered route.
			_, pattern := mux.Handler(r)
			if (pattern != toolCallPattern && !a.openGate(ctx)) || !a.issuerAvailable(ctx) {
				fail(w, unavailable)
				return
			}
		}
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}
func (a *App) reject(w http.ResponseWriter, r *http.Request, u string, e error) {
	if a.event(r.Context(), u, "reject", w.Header().Get("X-Trace-Id"), M{"reason": e.Error(), "route": r.Pattern}) != nil {
		e = unavailable
	}
	fail(w, e)
}
func (a *App) admin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := Actor{"enroll", "enroll"}
	if r.URL.Path != "/enroll" {
		var e error
		u, e = a.actor(r)
		if e != nil {
			a.reject(w, r, "anonymous", e)
			return
		}
	}
	reject := func(e error) { a.reject(w, r, u.ID, e) }
	switch r.URL.Path {
	case "/admin/v1/silences":
		result, e := a.silences(r, u)
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, result)
	case "/admin/v1/review-impact":
		var c Command
		raw, err := io.ReadAll(r.Body)
		if err != nil || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &c) != nil {
			reject(invalid)
			return
		}
		result, e := a.reviewImpact(ctx, u, c)
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, result)
	case "/admin/v1/deliveries", "/admin/v1/deliveries/resolve", "/admin/v1/deliveries/resolve-batch":
		result, e := a.deliveries(r, u)
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, result)
	case "/admin/v1/notifications":
		result, e := a.notices(r, u)
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, result)
	case "/admin/v1/workers":
		if u.Role != "operator" || a.scope(u) != "" {
			reject(denied)
			return
		}
		write(w, 200, a.Hub.Health())
	case "/admin/v1/lease-health":
		if (u.Role != "operator" && u.Role != "auditor") || a.scope(u) != "" {
			reject(denied)
			return
		}
		rows, e := a.leaseHealth(ctx)
		if e != nil {
			reject(unavailable)
			return
		}
		write(w, 200, rows)
	case "/admin/v1/alerts":
		alerts, e := a.alerts(ctx)
		if e != nil {
			reject(unavailable)
			return
		}
		write(w, 200, alerts)
	case "/admin/v1/jobs":
		rows, e := a.jobs(ctx, u, r.URL.Query().Get("oa_reconciliation") == "requested")
		if e != nil {
			reject(unavailable)
			return
		}
		write(w, 200, rows)
	case "/admin/v1/decisions":
		var c decision
		if decode(r.Body, &c) != nil {
			reject(invalid)
			return
		}
		if c.Action == "reconcile" {
			result, e := a.reconcile(ctx, u, c)
			if e != nil {
				reject(e)
				return
			}
			write(w, 200, result)
			return
		}
		if e := a.decide(ctx, u, c); e != nil {
			reject(e)
			return
		}
		write(w, 200, M{"ok": true})
	case "/admin/v1/federations":
		var q struct{ Source string }
		if (u.Role != "author" && u.Role != "reviewer" && u.Role != "operator") || a.scope(u) != "" || decode(r.Body, &q) != nil || a.sources[q.Source] == nil {
			reject(denied)
			return
		}
		if a.event(ctx, u.ID, "federation.inspect", q.Source, M{}) != nil {
			reject(unavailable)
			return
		}
		obs, err := a.sources[q.Source].inspect(ctx)
		if err != nil {
			reject(err)
			return
		}
		write(w, 200, obs)
	case "/admin/v1/imports", "/admin/v1/imports/operations":
		result, e := a.importAPI(r, u)
		if e != nil {
			reject(e)
			return
		}
		if r.URL.Path == "/admin/v1/imports/operations" {
			write(w, 200, result)
		} else {
			write(w, 201, result)
		}
	case "/admin/v1/sandbox":
		raw, e := io.ReadAll(r.Body)
		if e != nil {
			reject(invalid)
			return
		}
		result, e := a.simulate(ctx, u, raw)
		if e != nil {
			reject(e)
			return
		}
		target, _ := result["revision"].(string)
		if target == "" {
			target = "test-instance"
		}
		if a.event(ctx, u.ID, "sandbox", target, M{"outbound": false, "responseChecked": result["responseChecked"]}) != nil {
			reject(unavailable)
			return
		}
		write(w, 200, result)
	case "/admin/v1/preview":
		var c Command
		if u.Role != "reviewer" && u.Role != "operator" {
			reject(denied)
			return
		}
		if decode(r.Body, &c) != nil {
			reject(invalid)
			return
		}
		s, e := a.state(ctx)
		if e != nil {
			reject(unavailable)
			return
		}
		write(w, 200, a.preview(s, u, c))
	case "/admin/v1/validate":
		var test struct {
			ID    string
			Input json.RawMessage
		}
		if decode(r.Body, &test) != nil {
			reject(invalid)
			return
		}
		report, e := a.validate(ctx, u, test.ID, test.Input)
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, report)
	case "/admin/v1/events":
		if u.Role != "auditor" {
			reject(denied)
			return
		}
		v, e := a.auditPage(r, u)
		if r.URL.Query().Get("export") == "1" && e == nil {
			w.Header().Set("Content-Disposition", "attachment; filename=audit.json")
		}
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, v)
	case "/admin/v1/state":
		s, e := a.state(ctx)
		if e != nil {
			reject(unavailable)
			return
		}
		a.filter(&s, u)
		privileged := u.Role == "author" || u.Role == "operator" || u.Role == "reviewer" || u.Role == "auditor"
		reviews := M{}
		for id, rel := range s.Releases {
			review := a.review(s, rel)
			if privileged {
				if drift, ok := s.Drifts[id]; ok {
					review["analysis"] = drift
				} else if base := s.Releases[s.Active[rel.key()]]; base.Contract != nil && rel.Contract != nil && base.ID != id && (rel.Status == "pending" || rel.Status == "approved") {
					review["analysis"] = assess(s, base, rel.Contract, "candidate")
				}
			}
			reviews[id] = review
		}
		s.Drifts = nil
		delegate := ""
		if u.Role == "user" {
			delegate = u.ID
		}
		portal := a.portal(s, r.URL.Query().Get("instance"), delegate)
		for id, d := range s.Devices {
			d.Credential.KeyHash = ""
			d.Credential.Challenge = ""
			d.Credential.Invitation = ""
			s.Devices[id] = d
		}
		for id, g := range s.Grants {
			if u.Role == "user" && g.Delegate != u.ID {
				delete(s.Grants, id)
			}
		}
		stats, e := a.report(ctx)
		if e != nil {
			reject(e)
			return
		}
		accounts := M{}
		for name, x := range a.Accounts {
			accounts[name] = M{"project": x.Project, "write": x.Write}
		}
		for alias, f := range a.sources {
			if f.Projection != nil && privileged && (a.scope(u) == "" || a.scope(u) == f.System) {
				accounts["mcp/"+alias] = M{"system": f.System, "account": f.Account, "source": alias, "project": f.Project, "write": f.Approval, "zone": f.Zone}
			}
		}
		profiles := M{}
		for sys, p := range a.rest {
			if scope := a.scope(u); scope != "" && scope != sys {
				continue
			}
			for name, m := range a.members(s, sys) {
				accounts[name] = M{"blocked": s.Blocked[accountKey(sys, name)], "project": m.Project, "write": m.writes(), "system": sys, "disabled": m.Disabled, "auth": m.Auth}
			}
			profiles[sys] = M{"approval": p.Approval, "routes": p.Routes, "account": p.Account, "revision": p.fingerprint(), "auth": p.Auth}
		}
		s.Retired = nil
		if u.Role != "reviewer" && u.Role != "operator" {
			s.PendingAccounts = nil
			s.Online = nil
		}
		documents := M{}
		if u.Role == "author" {
			for name, d := range a.documents {
				if profiles[d.System] != nil {
					documents[name] = d.System
				}
			}
		}
		var policy M
		if privileged && a.scope(u) == "" {
			policy = M{"active": a.effectiveRules(&s), "pending": s.ReviewPending, "previous": s.ReviewPrevious}
		}
		s.ReviewActive, s.ReviewPending, s.ReviewPrevious = nil, nil, nil
		write(w, 200, M{"reviewPolicy": policy, "silenceManager": a.manager != nil && (u.Role == "operator" || u.Role == "auditor") && a.scope(u) == "", "leaseMonitor": (u.Role == "operator" || u.Role == "auditor") && a.scope(u) == "", "documents": documents, "rest": profiles, "reviews": reviews, "portal": portal, "actor": u, "state": s, "metrics": stats, "accounts": accounts, "connector": a.Backend})
	case "/admin/v1/probe":
		if u.Role != "reviewer" || a.scope(u) != "" {
			reject(denied)
			return
		}
		var body struct{ Account string }
		if decode(r.Body, &body) != nil {
			reject(invalid)
			return
		}
		var profile *restProfile
		var system string
		s, err := a.state(ctx)
		if err != nil {
			reject(unavailable)
			return
		}
		for sys := range a.rest {
			if m := a.member(s, sys, body.Account); m != nil {
				profile = m
				system = sys
			}
		}
		if _, ok := a.Accounts[body.Account]; !ok && profile == nil {
			reject(invalid)
			return
		}
		if a.event(ctx, u.ID, "probe", body.Account, M{"mode": "read-only"}) != nil {
			reject(unavailable)
			return
		}
		var probeErr error
		if profile != nil {
			probeErr = a.accountProbe(ctx, system, profile)
		} else {
			_, probeErr = a.send(ctx, body.Account, "", "probe", "", Input{})
		}
		if e := probeErr; e != nil {
			reject(e)
			return
		}
		write(w, 200, M{"mode": "read-only", "ok": true})
	default:
		var c Command
		raw, err := io.ReadAll(r.Body)
		if err != nil || !contract.Unique(raw, false) || decode(bytes.NewReader(raw), &c) != nil {
			reject(invalid)
			return
		}
		if u.Role == "enroll" {
			if !valid(c.ID) {
				reject(invalid)
				return
			}
			c.Reason = "device enrollment"
			u.ID = c.ID
		}
		if e := a.checkWriteSupport(ctx, u, c); e != nil {
			reject(e)
			return
		}
		result, e := a.change(ctx, u, c)
		if e != nil {
			reject(e)
			return
		}
		write(w, 200, result)
	}
}
func (a *App) catalog(s State, p Identity, service string, q map[string][]string) []M {
	items := []M{}
	s.grantIndex = map[string]map[string]Subscription{}
	for k, g := range s.Grants {
		if g.Instance != p.ID {
			continue
		}
		if s.grantIndex[g.Release] == nil {
			s.grantIndex[g.Release] = map[string]Subscription{}
		}
		s.grantIndex[g.Release][k] = g
	}
	for key := range s.Active {
		r, _, _, ok := s.permit(p.ID, key, "discover", p.Delegate, time.Now().Unix())
		if !ok || r.Service != service || !a.current(&s, r) {
			continue
		}
		risk := "R0"
		if r.Operation != "list" {
			risk = "R1"
			if r.Operation == "submit" {
				risk = "R2"
			}
		}
		skip := false
		for field, value := range map[string]string{"system": r.System, "risk": risk, "tag": r.Tag} {
			if v := q[field]; len(v) > 0 && v[0] != value {
				skip = true
			}
		}
		if !skip {
			item := M{"_meta": M{"eac/revision": r.ID, "eac/version": s.Version}, "name": r.Tool, "description": r.Description, "annotations": M{"readOnlyHint": r.Operation == "list"}}
			if r.MCP != nil {
				item["inputSchema"] = r.MCP.FederationSchema(r.Operation == "submit")
				item["outputSchema"] = a.sources[r.Source].Projection.OutputSchema()
			}
			if r.Contract != nil {
				item["inputSchema"] = r.Contract.InputSchema()
				item["outputSchema"] = r.Contract.OutputSchema()
			} else if r.MCP == nil {
				item["inputSchema"] = schema(r.Operation)
			}
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["name"].(string) < items[j]["name"].(string) })
	return items
}
func (a *App) runtime(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s, e := a.runtimeState(ctx)
	if e != nil {
		fail(w, unavailable)
		return
	}
	service := r.PathValue("service")
	var p Identity
	if r.Pattern == qwenPawMCP {
		auth := a.qwenPawAuth(service)
		if auth == nil {
			fail(w, denied)
			return
		}
		if r.URL.EscapedPath() != auth.path || r.URL.RawQuery != "" || r.URL.ForceQuery {
			fail(w, invalid)
			return
		}
		p, e = auth.identifyQwenPaw(a, r, s, service)
	} else if auth := a.octopAuth(service); auth != nil && r.Pattern == "POST /mcp/{service}" {
		if r.URL.EscapedPath() != auth.path || r.URL.RawQuery != "" || r.URL.ForceQuery {
			fail(w, invalid)
			return
		}
		p, e = auth.identifyOctop(a, r, s, service)
	} else {
		p, e = a.identify(r, s)
	}
	if e != nil {
		a.reject(w, r, "anonymous", e)
		return
	}
	var x Result
	switch r.Pattern {
	case "GET /v1/catalog/{service}":
		w.Header().Set("X-EAC-Version", strconv.Itoa(s.Version))
		rows := a.catalog(s, p, service, r.URL.Query())
		q := r.URL.Query()
		if q.Has("limit") || q.Has("page") {
			limit, e := strconv.Atoi(q.Get("limit"))
			page := 0
			if e == nil && q.Has("page") {
				page, e = strconv.Atoi(q.Get("page"))
			}
			if e != nil || limit < 1 || limit > 200 || page < 0 || page > 100000 {
				fail(w, invalid)
				return
			}
			w.Header().Set("X-Total-Count", strconv.Itoa(len(rows)))
			rows = rows[min(page*limit, len(rows)):min((page+1)*limit, len(rows))]
		}
		write(w, 200, rows)
		return
	case "GET /v1/results/{id}":
		id := r.PathValue("id")
		result, err := a.status(ctx, p, id)
		if err != nil || result.Ref == "" {
			a.reject(w, r, p.ID, denied)
			return
		}
		var blob []byte
		var items json.RawMessage
		if a.DB.QueryRow(ctx, "SELECT result_data FROM calls WHERE id=$1 AND result_until>now()", id).Scan(&blob) != nil || a.open("result/"+id, blob, &items) != nil || a.event(ctx, p.ID, "download", id, M{}) != nil {
			fail(w, unavailable)
			return
		}
		write(w, 200, items)
		return
	case "GET /v1/status/{id}":
		x, e = a.status(ctx, p, r.PathValue("id"))
	case "POST /mcp/{service}", qwenPawMCP:
		a.rpc(w, r, s, p, service)
		return
	default:
		rel := s.Releases[s.route(service+"/"+r.PathValue("tool"), p.ID)]
		var in Input
		if rel.Contract == nil && rel.MCP == nil {
			e = decode(r.Body, &in)
		} else {
			var raw []byte
			raw, e = io.ReadAll(r.Body)
			if e == nil {
				in, e = rel.parseInput(raw)
			}
		}
		if e != nil {
			a.reject(w, r, p.ID, invalid)
			return
		}
		if k := r.Header.Get("Idempotency-Key"); k != "" {
			if in.Key != "" && in.Key != k {
				fail(w, invalid)
				return
			}
			in.Key = k
		}
		if r.Header.Get("Prefer") == "respond-async" {
			ctx = context.WithValue(ctx, asyncKey{}, true)
		}
		x, e = a.callSnapshot(ctx, s, p, service+"/"+r.PathValue("tool"), in)
	}
	if x.ID != "" {
		w.Header().Set("X-Trace-Id", x.ID)
	}
	if e != nil {
		a.reject(w, r, p.ID, e)
		return
	}
	status := 200
	if x.Status == "PENDING_APPROVAL" || x.Status == "QUEUED" || x.Status == "LEASED" || x.Status == "DISPATCHING" || x.Status == "UNKNOWN" || x.Status == "RUNNING" {
		status = 202
	}
	write(w, status, x)
}

// The pilot implements stateless Streamable HTTP with JSON responses only.
func (a *App) rpc(w http.ResponseWriter, r *http.Request, s State, p Identity, service string) {
	var m struct {
		JSONRPC, Method string
		ID, Params      json.RawMessage
	}
	if decode(r.Body, &m) != nil || m.JSONRPC != "2.0" {
		fail(w, invalid)
		return
	}
	if len(m.ID) == 0 {
		w.WriteHeader(202)
		return
	}
	reply := M{"id": m.ID, "jsonrpc": "2.0"}
	employee := s.Devices[p.ID].externalWorkload()
	switch m.Method {
	case "initialize":
		var init struct{ ProtocolVersion string }
		json.Unmarshal(m.Params, &init)
		version := "2025-11-25"
		if init.ProtocolVersion == "2025-06-18" || init.ProtocolVersion == "2025-03-26" {
			version = init.ProtocolVersion
		}
		capabilities := M{"tools": M{}}
		if !employee {
			capabilities["resources"], capabilities["prompts"] = M{}, M{}
		}
		reply["result"] = M{"protocolVersion": version, "serverInfo": M{"name": "eac", "version": "1.1.0-dev"}, "capabilities": capabilities}
	case "ping":
		reply["result"] = M{}
	case "resources/list", "resources/read", "resources/templates/list", "prompts/list", "prompts/get":
		if employee {
			reply["error"] = M{"code": -32601, "message": "Method not found"}
			break
		}
		result, e := a.assets(s, p, service, m.Method, m.Params)
		if e != nil {
			reply["error"] = M{"code": -32602, "message": e.Error()}
		} else {
			reply["result"] = result
		}
	case "tools/list":
		if employee && service == "oa" {
			reply["result"] = M{"tools": a.employeeOATools(s, p)}
		} else if employee && service == "gitlab" {
			reply["result"] = M{"tools": a.employeeGitLabTools(s, p)}
		} else if employee && gitLabDeliverySystem(service) {
			reply["result"] = M{"tools": []M{}}
		} else if employee {
			reply["result"] = M{"tools": a.employeeJiraTools(s, p)}
		} else {
			reply["result"] = M{"tools": a.catalog(s, p, service, nil)}
		}
	case "tools/call":
		var params struct {
			Name      string
			Arguments json.RawMessage
		}
		if json.Unmarshal(m.Params, &params) != nil || !valid(params.Name) {
			reply["error"] = M{"code": -32602, "message": "INVALID_ARGUMENT"}
			break
		}
		if employee && service == "oa" {
			reply["result"] = a.callEmployeeOA(w, r, s, p, params.Name, params.Arguments)
			break
		}
		if employee && service == "gitlab" {
			reply["result"] = a.callEmployeeGitLab(w, r, s, p, params.Name, params.Arguments)
			break
		}
		if employee && service == gitLabTestSystem {
			reply["result"] = a.callGitLabTestDelivery(w, r, s, p, params.Name, params.Arguments)
			break
		}
		if employee && service == gitLabChangeSystem {
			reply["result"] = a.callGitLabChange(w, r, s, p, params.Name, params.Arguments)
			break
		}
		if employee {
			reply["result"] = a.callEmployeeJira(w, r, s, p, params.Name, params.Arguments)
			break
		}
		rel := s.Releases[s.route(service+"/"+params.Name, p.ID)]
		if len(params.Arguments) == 0 {
			params.Arguments = json.RawMessage("{}")
		}
		in, err := rel.parseInput(params.Arguments)
		if err != nil {
			reply["error"] = M{"code": -32602, "message": "INVALID_ARGUMENT"}
			break
		}
		x, e := a.callSnapshot(r.Context(), s, p, service+"/"+params.Name, in)
		raw, _ := json.Marshal(x)
		if e != nil {
			a.event(r.Context(), p.ID, "reject", w.Header().Get("X-Trace-Id"), M{"reason": e.Error()})
			raw = []byte(e.Error())
		}
		result := M{"content": []M{{"type": "text", "text": string(raw)}}, "isError": e != nil}
		if (rel.Contract != nil || rel.MCP != nil) && e == nil {
			result["structuredContent"] = x
		}
		reply["result"] = result
	default:
		reply["error"] = M{"code": -32601, "message": "Method not found"}
	}
	write(w, 200, reply)
}
