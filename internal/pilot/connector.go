package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/redis/go-redis/v9"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

type Backend struct {
	Endpoint, Environment, Zone, Network string
	Writes                               bool
	client                               *http.Client
}

func (b *Backend) Fingerprint() string {
	return digest([]any{"tickets-v1", b.Endpoint, b.Zone, b.Network, b.Environment, b.Writes})
}
func (b *Backend) Init() error { return b.initClient(false) }
func (b *Backend) initClient(bao bool) error {
	u, e := url.Parse(b.Endpoint)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Port() != "" && u.Port() != "443" && u.Port() != "8080" && !(bao && u.Port() == "8200") || u.Scheme != "https" && !(b.Endpoint == "http://tickets:8080" && b.Environment == "test") {
		return invalid
	}
	_, network, e := net.ParseCIDR(b.Network)
	if e != nil {
		return invalid
	}
	b.client = &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{
		MaxConnsPerHost: 32, MaxIdleConnsPerHost: 32, IdleConnTimeout: 20 * time.Second,
		DialContext: func(ctx context.Context, proto, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || host != u.Hostname() {
				return nil, denied
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if network.Contains(ip.IP) && ip.IP.IsGlobalUnicast() {
					d := net.Dialer{Timeout: 2 * time.Second}
					return d.DialContext(ctx, proto, net.JoinHostPort(ip.IP.String(), port))
				}
			}
			return nil, denied
		}}}
	return nil
}

var downstream = errors.New("DOWNSTREAM_FAILURE")
var business = errors.New("BUSINESS_DENIED")

type Input struct {
	args  M
	Title string `json:"title,omitempty"`
	Key   string `json:"key,omitempty"`
	Page  int    `json:"page,omitempty"`
}

func (in Input) check(op string) bool {
	if op != "list" {
		return ticket.ValidTitle(in.Title) && valid(in.Key) && in.Page == 0
	}
	return in.Key == "" && in.Title == "" && in.Page >= 0 && in.Page <= 5
}
func (a *App) send(ctx context.Context, name, who, op, id string, in Input) ([]ticket.Item, error) {
	acct, ok := a.Accounts[name]
	if !ok {
		return nil, denied
	}
	if a.OAuth.Account == name {
		token, e := a.businessToken(ctx)
		if e != nil {
			return nil, e
		}
		acct.Token = token
	} else if len(acct.Token) < 32 {
		return nil, denied
	}
	path := "/tickets"
	method := "GET"
	var body []byte
	switch op {
	case "probe":
		path = "/health"
	case "create", "submit":
		if !a.Backend.Writes || !acct.Write {
			return nil, denied
		}
		method = "POST"
		body, _ = json.Marshal(ticket.Item{Requester: who, Project: acct.Project, Title: in.Title})
	case "list", "receipt":
		path += "?" + url.Values{"project": {acct.Project}, "requester": {who}, "requestId": {id}}.Encode()
	default:
		return nil, invalid
	}
	req, e := http.NewRequestWithContext(ctx, method, a.Backend.Endpoint+path, bytes.NewReader(body))
	if e != nil {
		return nil, invalid
	}
	req.Header.Set("Authorization", "Bearer "+acct.Token)
	req.Header.Set("X-Account", name)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", id)
	}
	transport := a.Transport
	if transport == nil {
		transport = a.Backend
	}
	resp, e := transport.Execute(req)
	if e != nil {
		return nil, downstream
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 409 {
		return nil, business
	}
	if resp.StatusCode != 200 {
		return nil, downstream
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(raw) > 65536 {
		return nil, downstream
	}
	if op == "probe" {
		var h struct{ Idempotent, Write bool }
		if json.Unmarshal(raw, &h) != nil || acct.Write && (!h.Idempotent || !h.Write) {
			return nil, business
		}
		return nil, nil
	}
	var items []ticket.Item
	if json.Unmarshal(raw, &items) != nil || len(items) > 51 || op != "list" && len(items) != 1 {
		return nil, downstream
	}
	for _, x := range items {
		if x.Project != acct.Project || x.Requester != who || x.ID <= 0 || !ticket.ValidTitle(x.Title) {
			return nil, downstream
		}
	}
	start := min(len(items), 10*in.Page)
	return items[start:min(len(items), start+10)], nil
}

// Use one Redis clock for all three limits, even across replicas with clock skew.
var quotaScript = redis.NewScript(`local clock=redis.call('TIME')
local now=clock[1]
for i,k in ipairs(KEYS) do
    local bucket=k..':'..now
    local n=redis.call('INCR',bucket)
    if n==1 then redis.call('EXPIRE',bucket,2) end
    if n>tonumber(ARGV[i]) then
        if i==3 then return tonumber(clock[2])-1000000 end
        return 0
    end
end
return 1`)

func (a *App) quota(ctx context.Context, id, key string) error {
	return a.admit(ctx, id, key, false)
}

// A synchronous read can wait once at a tool window boundary. Redis must
// admit it against all three fresh counters before we reserve a call.
func (a *App) admit(ctx context.Context, id, key string, read bool) error {
	keys := []string{"tenant", "instance:" + id, "tool:" + key}
	check := func() (int, error) { return quotaScript.Run(ctx, a.Cache, keys, 500, 160, 320).Int() }
	n, err := check()
	if err == nil && read && n < 0 && n >= -int(maxReadWait/time.Microsecond) {
		if err = a.slots.waitWindow(ctx, time.Duration(-n)*time.Microsecond); err != nil {
			return err
		}
		n, err = check()
	}
	if err != nil {
		return unavailable
	}
	if n != 1 {
		return limited
	}
	return nil
}
