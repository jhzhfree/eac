package pilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jhzhfree/eac/internal/contract"
	"github.com/jhzhfree/eac/internal/iam"
)

// Only the execution zone has a service token. Dynamic roles are explicitly
// bound to an account, project, endpoint and permission ceiling by deployment.
type leaseRole struct {
	System, Name, Project, Auth, Mount, Field, Endpoint string
	Write                                               bool
}
type baoConfig struct {
	Reconcile                           []string `json:"reconcile,omitempty"`
	Endpoint, Network, TokenFile, Mount string
	Roles                               map[string]leaseRole
}
type baoClient struct {
	database *dbQueue
	group    *leaseGroup
	queue    *leaseQueue
	cfg      baoConfig
	backend  *Backend
	mu       sync.Mutex
	pending  map[string]time.Time
	slots    chan struct{}
}

var baoVersion = regexp.MustCompile("^bao:[1-9][0-9]{0,8}$")
var dynamicVersion = regexp.MustCompile("^lease:[a-zA-Z0-9_-]{1,64}$")

// RegisterBao installs the execution zone's pinned OpenBao API configuration.
func (a *App) RegisterBao(raw string) error {
	var c baoConfig
	if !contract.Unique([]byte(raw), false) || decode(strings.NewReader(raw), &c) != nil || !valid(c.Mount) || !filepath.IsAbs(c.TokenFile) || len(c.Roles) > 64 {
		return invalid
	}
	backend, e := pinnedHTTPS(c.Endpoint, c.Network, true)
	if e != nil {
		return e
	}
	for role, p := range c.Roles {
		profile := a.rest[p.System]
		if !valid(role, p.Name, p.Project, p.Mount, p.Field) || profile == nil || profile.backend.Zone != a.Backend.Zone || profile.Endpoint != p.Endpoint || p.Auth != "apiKey" && p.Auth != "bearer" {
			return invalid
		}
	}
	seen := map[string]bool{}
	for _, role := range c.Reconcile {
		if _, ok := c.Roles[role]; !ok || seen[role] {
			return invalid
		}
		seen[role] = true
	}
	a.bao = &baoClient{cfg: c, backend: backend, pending: map[string]time.Time{}, slots: make(chan struct{}, 128)}
	return nil
}

func pinnedHTTPS(endpoint, network string, bao bool) (*Backend, error) {
	b := &Backend{Endpoint: endpoint, Network: network}
	if !strings.HasPrefix(endpoint, "https://") || strings.ContainsAny(endpoint, "?#") || b.initClient(bao) != nil {
		return nil, invalid
	}
	return b, nil
}
func tokenFile(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", unavailable
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		return "", unavailable
	}
	data, e := io.ReadAll(io.LimitReader(f, 8193))
	v := strings.TrimSpace(string(data))
	if e != nil || len(data) > 8192 || len(v) < 16 || strings.ContainsAny(v, " \r\n\t") {
		return "", unavailable
	}
	return v, nil
}
func (b *baoClient) call(ctx context.Context, method, path string, payload []byte, out any) error {
	token, e := tokenFile(b.cfg.TokenFile)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, method, b.backend.Endpoint+"/v1/"+path, bytes.NewReader(payload))
	if e != nil {
		return invalid
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Content-Type", "application/json")
	resp, e := b.backend.Execute(req)
	if e != nil {
		return unavailable
	}
	defer resp.Body.Close()
	if out == nil {
		if resp.StatusCode == 204 {
			return nil
		}
		return unavailable
	}
	if method == "LIST" && resp.StatusCode == 404 {
		return noInventory
	}
	if resp.StatusCode != 200 {
		return unavailable
	}
	limit := 32768
	if method == "LIST" {
		limit = 2 << 20
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if e != nil || len(data) > limit || !contract.Unique(data, false) || json.Unmarshal(data, out) != nil {
		return unavailable
	}
	return nil
}

type credentialDocument struct {
	System, Name, Project, Auth, Environment, Zone, Endpoint, Secret string
	Write                                                            bool
}

func (p *restProfile) withCredential(file credentialDocument) (*restProfile, error) {
	b := p.binding
	if !validSecret(file.Secret) || len(file.Secret) > 8192 || file.System != b.System || file.Name != p.Account || file.Auth != p.Auth || file.Project != p.Project || file.Write != b.Write || file.Zone != p.backend.Zone || file.Environment != p.backend.Environment || file.Endpoint != p.Endpoint {
		return nil, denied
	}
	member := *p
	member.secret = file.Secret
	return &member, nil
}

func (b *baoClient) kv(ctx context.Context, p *restProfile, latest bool) (*restProfile, int, error) {
	var result struct {
		Data struct {
			Data     credentialDocument
			Metadata struct {
				Version   int
				Destroyed bool
				Deleted   string `json:"deletion_time"`
			}
		}
	}
	binding := p.binding
	path := b.cfg.Mount + "/data/" + p.backend.Environment + "/" + p.backend.Zone + "/" + binding.System + "/" + binding.Name
	if !valid(p.backend.Environment, p.backend.Zone) || !baoVersion.MatchString(binding.Version) {
		return nil, 0, denied
	}
	if !latest {
		path += "?version=" + strings.TrimPrefix(binding.Version, "bao:")
	}
	if e := b.call(ctx, "GET", path, nil, &result); e != nil {
		return nil, 0, e
	}
	m := result.Data.Metadata
	if m.Version < 1 || m.Version > 999999999 || m.Destroyed || m.Deleted != "" || !latest && "bao:"+strconv.Itoa(m.Version) != binding.Version {
		return nil, 0, denied
	}
	member, e := p.withCredential(result.Data.Data)
	return member, m.Version, e
}

// Lease capacity includes failed revocations. Saturation stops issuance.
func (b *baoClient) issue(ctx context.Context, p *restProfile) (*restProfile, error) {
	binding := p.binding
	role := strings.TrimPrefix(binding.Version, "lease:")
	r, ok := b.cfg.Roles[role]
	if b.database == nil && (b.queue == nil || !b.queue.attached()) || !ok || r.System != binding.System || r.Name != p.Account || r.Auth != p.Auth || r.Project != p.Project || r.Write != binding.Write || r.Endpoint != p.Endpoint {
		return nil, denied
	}
	select {
	case b.slots <- struct{}{}:
	default:
		return nil, unavailable
	}
	var tx pgx.Tx
	if b.database != nil {
		var err error
		tx, err = b.database.begin(ctx, true)
		if err != nil {
			<-b.slots
			return nil, err
		}
		defer tx.Rollback(ctx)
	}
	if b.group != nil {
		lock, e := b.group.lock(ctx, false)
		if e != nil {
			<-b.slots
			return nil, unavailable
		}
		defer lock.Close()
	}
	var result struct {
		ID       string `json:"lease_id"`
		Duration int    `json:"lease_duration"`
		Data     map[string]any
	}
	prefix := r.Mount + "/creds/" + role
	if e := b.call(ctx, "GET", prefix, nil, &result); e != nil || !strings.HasPrefix(result.ID, prefix+"/") || len(result.ID) > 1024 || strings.Contains(result.ID, "..") {
		<-b.slots
		return nil, unavailable
	}
	member := *p
	member.secret, _ = result.Data[r.Field].(string)
	if tx != nil {
		owner := iam.ID()
		saved, e := b.database.insert(ctx, tx, result.ID, owner)
		if e != nil || !saved || tx.Commit(ctx) != nil {
			tx.Rollback(ctx)
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if (e != nil || saved) && !b.revoke(c, result.ID) {
				log.Print("credential.queue.writeFailed")
			}
			<-b.slots
			return nil, unavailable
		}
		member.release = sync.OnceFunc(func() {
			defer func() { <-b.slots }()
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
			defer cancel()
			confirmed := b.revoke(c, result.ID)
			if b.database.finish(c, digest(result.ID), owner, confirmed) != nil || !confirmed {
				log.Print("credential.revoke.pending")
			}
		})
		if result.Duration < 30 || result.Duration > 86400 || !validSecret(member.secret) || len(member.secret) > 8192 {
			member.release()
			return nil, denied
		}
		return &member, nil
	}
	expiry := time.Now().Add(time.Duration(min(max(result.Duration, 30), 86400)) * time.Second)
	member.release = sync.OnceFunc(func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if b.revoke(c, result.ID) && b.queue.ack(result.ID) {
			<-b.slots
			return
		}
		b.deferLease(result.ID, expiry)
	})
	if b.queue.store(result.ID, expiry) != nil {
		log.Print("credential.queue.writeFailed")
		member.release()
		return nil, unavailable
	}
	if result.Duration < 30 || result.Duration > 86400 || !validSecret(member.secret) || len(member.secret) > 8192 {
		member.release()
		return nil, denied
	}
	return &member, nil
}
func (b *baoClient) revoke(ctx context.Context, id string) bool {
	body, _ := json.Marshal(M{"lease_id": id, "sync": true})
	return b.call(ctx, "PUT", "sys/leases/revoke", body, nil) == nil
}
func (b *baoClient) retry(ctx context.Context) {
	b.mu.Lock()
	pending := make(map[string]time.Time, len(b.pending))
	for id, expiry := range b.pending {
		pending[id] = expiry
	}
	b.mu.Unlock()
	for id, expiry := range pending {
		if ctx.Err() != nil {
			return
		}
		if !b.revoke(ctx, id) || !b.queue.ack(id) {
			if time.Now().Before(expiry) {
				continue
			}
			log.Print("credential.revoke.unconfirmed")
			continue
		}
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
		<-b.slots
	}
}

// RunLeaseCleanup retries failed remote revocations without retaining business credentials.
func (a *App) RunLeaseCleanup(ctx context.Context) {
	if a.bao == nil {
		return
	}
	a.sweepLeases(ctx)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.sweepLeases(ctx)
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
			a.bao.retry(final)
			cancel()
			return
		}
	}
}
func (p *restProfile) finish() {
	if p.release != nil {
		p.release()
	}
}
