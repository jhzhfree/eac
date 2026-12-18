package zone

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/ticket"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

// TLS loads a dedicated worker CA and peer key pair from a mounted directory.
func TLS(dir string, server bool) (*tls.Config, error) {
	cert, e := tls.LoadX509KeyPair(dir+"/tls.crt", dir+"/tls.key")
	if e != nil {
		return nil, e
	}
	raw, e := os.ReadFile(dir + "/ca.crt")
	if e != nil {
		return nil, e
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return nil, ErrRejected
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: pool}
	if server {
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return cfg, nil
}

// LoadHub loads independent task signing material and immutable zone registrations.
func LoadHub(dir string) (*Hub, error) {
	key, e := os.ReadFile(dir + "/seed")
	if e != nil || len(key) != 32 {
		return nil, ErrRejected
	}
	raw, e := os.ReadFile(dir + "/routes.json")
	var routes []Binding
	if e != nil || json.Unmarshal(raw, &routes) != nil {
		return nil, ErrRejected
	}
	return New(routes, ed25519.NewKeyFromSeed(key))
}

type worker struct {
	binding Binding
	key     ed25519.PublicKey
	origin  string
	client  *http.Client
}

func (w *worker) post(ctx context.Context, path string, in receipt, out *signed) error {
	body, _ := json.Marshal(in)
	r, e := http.NewRequestWithContext(ctx, "POST", w.origin+"/v1/"+path, bytes.NewReader(body))
	if e != nil {
		return e
	}
	r.Header.Set("Content-Type", "application/json")
	res, e := w.client.Do(r)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode == 204 {
		return nil
	}
	if res.StatusCode != 200 || out == nil {
		return ErrRejected
	}
	raw, e := io.ReadAll(io.LimitReader(res.Body, 8193))
	if e != nil || len(raw) > 8192 || json.Unmarshal(raw, out) != nil {
		return ErrRejected
	}
	return nil
}
func (w *worker) verify(job signed) bool {
	t := job.Task
	_, e := hex.DecodeString(t.Revision)
	return e == nil && len(t.Revision) == 64 && t.Binding == w.binding && ticket.Code.MatchString(t.ID) && t.Nonce != "" && t.Fence > 0 && time.Until(t.Deadline) > 0 && time.Until(t.Deadline) <= 8*time.Second && ed25519.Verify(w.key, t.message(), job.Signature)
}
func (w *worker) step(ctx context.Context, run func(context.Context, Task) ([]ticket.Item, error)) error {
	var job signed
	if e := w.post(ctx, "pull", receipt{}, &job); e != nil {
		return e
	}
	if job.Signature == nil {
		return nil
	}
	if !w.verify(job) {
		return ErrRejected
	}
	t := job.Task
	ctx, cancel := context.WithDeadline(ctx, t.Deadline)
	defer cancel()
	ack := receipt{Nonce: t.Nonce, Fence: t.Fence}
	if e := w.post(ctx, "claim", ack, nil); e != nil || ctx.Err() != nil {
		return ErrRejected
	}
	items, e := run(ctx, t)
	if e == nil {
		ack.Items = items
		ack.Success = true
	}
	return w.post(ctx, "complete", ack, nil)
}

// Run polls serially with bounded backoff. A failed receipt never retries execution.
func Run(ctx context.Context, dir, origin string, b Binding, run func(context.Context, Task) ([]ticket.Item, error)) error {
	cfg, e := TLS(dir, false)
	if e != nil {
		return e
	}
	b.Certificate = Fingerprint(cfg.Certificates[0].Certificate[0])
	key, e := os.ReadFile(dir + "/signing.pub")
	if e != nil || len(key) != 32 || !b.valid() {
		return ErrRejected
	}
	u, e := url.Parse(origin)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host {
		return ErrRejected
	}
	tr := &http.Transport{TLSClientConfig: cfg, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, TLSHandshakeTimeout: 2 * time.Second, ResponseHeaderTimeout: 3 * time.Second, IdleConnTimeout: 10 * time.Second}
	defer tr.CloseIdleConnections()
	w := worker{b, key, origin, &http.Client{Transport: tr, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	delay := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			if e = w.step(ctx, run); e != nil {
				delay = min(delay*2+250*time.Millisecond, 3*time.Second)
			} else {
				delay = 250 * time.Millisecond
			}
		}
	}
}
