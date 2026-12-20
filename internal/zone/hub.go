// Package zone dispatches typed, short-lived business operations over an outbound mTLS channel.
package zone

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Binding identifies one authorized worker and its pinned connector profile.
type Binding struct {
	Tenant      string `json:"tenant"`
	Environment string `json:"environment"`
	Zone        string `json:"zone"`
	Profile     string `json:"profile"`
	Certificate string `json:"certificate"`
}

// Task has no destination, bearer token or arbitrary request headers.
type Task struct {
	Payload []byte `json:"payload,omitempty"`
	Binding
	ID        string    `json:"invocationId"`
	Revision  string    `json:"revisionHash"`
	Nonce     string    `json:"nonce"`
	Fence     uint64    `json:"fencingToken,string"`
	Deadline  time.Time `json:"deadline"`
	Account   string    `json:"account"`
	Project   string    `json:"project"`
	Who       string    `json:"requester"`
	Operation string    `json:"operation"`
	Title     string    `json:"title"`
	Page      int       `json:"page"`
}
type signed struct {
	Task      Task   `json:"task"`
	Signature []byte `json:"signature"`
}

// Result carries one bounded, projected business response.
type Result struct {
	MCP               json.RawMessage  `json:"mcp,omitempty"`
	Isolated          bool             `json:"isolated,omitempty"`
	Items             []ticket.Item    `json:"items,omitempty"`
	Records           []map[string]any `json:"records,omitempty"`
	CredentialVersion int              `json:"credentialVersion,omitempty"`
	ReceiptID         int64            `json:"receiptId,omitempty"`
	SourceChanged     bool             `json:"sourceChanged,omitempty"`
	ReceiptNotApplied bool             `json:"receiptNotApplied,omitempty"`
}
type receipt struct {
	Result
	Nonce string `json:"nonce"`
	Fence uint64 `json:"fencingToken,string"`

	Success bool `json:"success"`
}
type lease struct {
	job        signed
	claimed    bool
	authorized bool
	check      func(context.Context) bool
	done       chan receipt
}
type lane struct {
	binding Binding
	seen    time.Time
	pending map[string]*lease
}

// Hub tracks only live leases. PostgreSQL owns invocation state across restarts.
type Hub struct {
	mu      sync.Mutex
	routes  map[string]*lane
	workers map[string]*lane
	key     ed25519.PrivateKey
	counter atomic.Uint64
}

// ErrOffline indicates the operation was never claimed.
var ErrOffline = errors.New("WORKER_OFFLINE")

// ErrUncertain means the worker could have dispatched a write.
var ErrUncertain = errors.New("WORKER_UNCERTAIN")

// ErrRejected means final authorization failed.
var ErrRejected = errors.New("WORKER_REJECTED")

// Fingerprint returns the SHA256 pin of a DER certificate.
func Fingerprint(raw []byte) string { x := sha256.Sum256(raw); return hex.EncodeToString(x[:]) }
func (b Binding) valid() bool {
	for _, v := range []string{b.Tenant, b.Environment, b.Zone} {
		if !ticket.Code.MatchString(v) {
			return false
		}
	}
	for _, v := range []string{b.Profile, b.Certificate} {
		if _, e := hex.DecodeString(v); e != nil || len(v) != 64 {
			return false
		}
	}
	return true
}

// New rejects ambiguous zone or certificate registrations within one deployment.
func New(routes []Binding, key ed25519.PrivateKey) (*Hub, error) {
	if len(key) != ed25519.PrivateKeySize || len(routes) == 0 {
		return nil, ErrRejected
	}
	h := &Hub{key: key, routes: map[string]*lane{}, workers: map[string]*lane{}}
	h.counter.Store(uint64(time.Now().UnixNano()))
	for _, b := range routes {
		if !b.valid() || b.Tenant != routes[0].Tenant || b.Environment != routes[0].Environment || h.routes[b.Zone] != nil || h.workers[b.Certificate] != nil {
			return nil, ErrRejected
		}
		l := &lane{binding: b, pending: map[string]*lease{}}
		h.routes[b.Zone] = l
		h.workers[b.Certificate] = l
	}
	return h, nil
}

// Route returns the deployment binding, even when the worker is offline.
func (h *Hub) Route(zone string) (Binding, bool) {
	if h != nil && h.routes[zone] != nil {
		return h.routes[zone].binding, true
	}
	return Binding{}, false
}

// Health reports authenticated polls without exposing task contents.
func (h *Hub) Health() map[string]any {
	out := map[string]any{}
	if h == nil {
		return out
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, l := range h.routes {
		out[k] = map[string]any{"lastSeen": l.seen, "online": time.Since(l.seen) < 4*time.Second, "pending": len(l.pending)}
	}
	return out
}
func (t Task) message() []byte {
	raw, _ := json.Marshal(t)
	return append([]byte("EAC/worker/v1\n"), raw...)
}

// Execute waits for a matching authenticated receipt. Unclaimed leases may be safely retried.
func (h *Hub) Execute(ctx context.Context, t Task, check func(context.Context) bool) ([]ticket.Item, error) {
	res, err := h.Dispatch(ctx, t, check)
	return res.Items, err
}

// Dispatch issues a signed, single-claim task and waits for a bounded receipt.
func (h *Hub) Dispatch(ctx context.Context, t Task, check func(context.Context) bool) (Result, error) {
	if len(t.Payload) > 128<<10 {
		return Result{}, ErrRejected
	}
	l := h.routes[t.Zone]
	if l == nil || t.Binding != l.binding || check == nil {
		return Result{}, ErrRejected
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	t.Deadline, _ = ctx.Deadline()
	t.Deadline = t.Deadline.UTC()
	t.Nonce = iam.ID()
	t.Fence = h.counter.Add(1)
	v := &lease{job: signed{t, ed25519.Sign(h.key, t.message())}, check: check, done: make(chan receipt, 1)}
	h.mu.Lock()
	if len(l.pending) >= 16 || time.Since(l.seen) > 4*time.Second {
		h.mu.Unlock()
		return Result{}, ErrOffline
	}
	l.pending[t.Nonce] = v
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(l.pending, t.Nonce); h.mu.Unlock() }()
	select {
	case r := <-v.done:
		if !r.Success {
			if r.Nonce == "" {
				return Result{}, ErrRejected
			}
			return Result{}, ErrUncertain
		}
		return r.Result, nil
	case <-ctx.Done():
		h.mu.Lock()
		claimed := v.claimed
		delete(l.pending, t.Nonce)
		h.mu.Unlock()
		if claimed {
			return Result{}, ErrUncertain
		}
		return Result{}, ErrOffline
	}
}
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reject := func() { w.WriteHeader(403) }
	if r.Method != "POST" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		reject()
		return
	}
	l := h.workers[Fingerprint(r.TLS.PeerCertificates[0].Raw)]
	if l == nil {
		reject()
		return
	}
	var in receipt
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF {
		reject()
		return
	}
	h.mu.Lock()
	if r.URL.Path == "/v1/pull" {
		l.seen = time.Now()
		for _, v := range l.pending {
			if !v.claimed && time.Now().Before(v.job.Task.Deadline) {
				job := v.job
				h.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(job)
				return
			}
		}
		h.mu.Unlock()
		w.WriteHeader(204)
		return
	}
	v := l.pending[in.Nonce]
	if v == nil || in.Fence != v.job.Task.Fence || !time.Now().Before(v.job.Task.Deadline) {
		h.mu.Unlock()
		reject()
		return
	}
	switch {
	case r.URL.Path == "/v1/claim" && !v.claimed:
		v.claimed = true
		h.mu.Unlock()
		ctx, cancel := context.WithDeadline(r.Context(), v.job.Task.Deadline)
		defer cancel()
		ok := v.check(ctx)
		h.mu.Lock()
		if l.pending[in.Nonce] != v || !ok || ctx.Err() != nil {
			delete(l.pending, in.Nonce)
			h.mu.Unlock()
			select {
			case v.done <- receipt{}:
			default:
			}
			reject()
			return
		}
		v.authorized = true
	case r.URL.Path == "/v1/complete" && v.authorized:
		delete(l.pending, in.Nonce)
		v.done <- in
	default:
		h.mu.Unlock()
		reject()
		return
	}
	h.mu.Unlock()
	w.WriteHeader(204)
}
