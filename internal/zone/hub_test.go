package zone

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTaskBoundaries(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	b := Binding{"tenant", "test", "branch", Fingerprint(nil), Fingerprint([]byte("client"))}
	h, e := New([]Binding{b}, key)
	if e != nil {
		t.Fatal(e)
	}
	w := worker{binding: b, key: pub}
	task := Task{Binding: b, ID: iam.ID(), Revision: Fingerprint(nil), Operation: "list"}
	check := func(context.Context) bool { return true }
	if _, e = h.Execute(t.Context(), task, check); e != ErrOffline {
		t.Fatal("offline")
	}
	// Exercise the handler after the TLS boundary. Compose tests cover the handshake.
	send := func(cert, path string, in receipt) (int, signed) {
		raw, _ := json.Marshal(in)
		r := httptest.NewRequest("POST", "https://example.com/v1/"+path, bytes.NewReader(raw))
		c := &x509.Certificate{Raw: []byte(cert)}
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{c}, VerifiedChains: [][]*x509.Certificate{{c}}}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var v signed
		if rec.Code == 200 && json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatal("missing task")
		}
		return rec.Code, v
	}
	if s, _ := send("other", "pull", receipt{}); s != 403 {
		t.Fatal("other certificate")
	}
	send("client", "pull", receipt{})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := h.Execute(ctx, task, check); done <- err }()
	var j signed
	for i := 0; i < 100; i++ {
		status, v := send("client", "pull", receipt{})
		if status == 200 {
			j = v
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !w.verify(j) {
		t.Fatal("signature")
	}
	for _, edit := range []func(*Task){
		func(v *Task) { v.Zone = "other" }, func(v *Task) { v.Tenant = "other" }, func(v *Task) { v.Environment = "production" }, func(v *Task) { v.Deadline = time.Now().Add(-time.Second) },
	} {
		v := j
		edit(&v.Task)
		v.Signature = ed25519.Sign(key, v.Task.message())
		if w.verify(v) {
			t.Fatal("scope violation")
		}
	}
	forged := j
	forged.Task.Title = "changed"
	if w.verify(forged) {
		t.Fatal("tampering")
	}
	ack := receipt{Nonce: j.Task.Nonce, Fence: j.Task.Fence, Success: true}
	for _, tc := range []struct {
		path string
		want int
	}{{"complete", 403}, {"claim", 204}, {"claim", 403}, {"complete", 204}, {"complete", 403}} {
		stale := ack
		stale.Fence--
		if status, _ := send("client", tc.path, stale); status != 403 {
			t.Fatal("stale fence")
		}
		if status, _ := send("client", tc.path, ack); status != tc.want {
			t.Fatal(tc, status)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
