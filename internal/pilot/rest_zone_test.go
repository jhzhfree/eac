package pilot

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/zone"
)

// Use temporary test-only trust material and the production pull/claim/complete protocol.
func startWorker(t *testing.T, gateway, worker *App) {
	t.Helper()
	dir := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	check(e)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	check(e)
	for _, name := range []string{"ca.crt", "tls.crt"} {
		check(os.WriteFile(dir+"/"+name, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	}
	raw, e := x509.MarshalPKCS8PrivateKey(key)
	check(e)
	check(os.WriteFile(dir+"/tls.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), 0600))
	verify, sign, e := ed25519.GenerateKey(rand.Reader)
	check(e)
	check(os.WriteFile(dir+"/signing.pub", verify, 0600))
	b := zone.Binding{Tenant: "demo", Environment: "test", Zone: worker.Backend.Zone, Profile: worker.WorkerProfile(), Certificate: zone.Fingerprint(der)}
	gateway.Hub, e = zone.New([]zone.Binding{b}, sign)
	check(e)
	server := httptest.NewUnstartedServer(gateway.Hub)
	server.TLS, e = zone.TLS(dir, true)
	check(e)
	server.StartTLS()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- zone.Run(ctx, dir, server.URL, b, worker.ExecuteWorker) }()
	t.Cleanup(func() { cancel(); server.Close(); <-done })
	for range 300 {
		if gateway.Hub.Health()[b.Zone].(map[string]any)["online"] == true {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("worker offline")
}
