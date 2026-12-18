package pilot

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/jhzhfree/eac/internal/ticket"
)

const mockURL = "https://mock:8443"

func networkSchema(t *testing.T) string {
	s := os.Getenv("EAC_BENCH_SCHEMA")
	if !regexp.MustCompile("^test_[a-f0-9]{24}$").MatchString(s) {
		t.Fatal("expected a fresh benchmark schema")
	}
	return s
}

// Each process receives one private key and the disposable benchmark CA.
func benchTLS(t *testing.T) *tls.Config {
	pair, err := tls.LoadX509KeyPair("/tls/node.crt", "/tls/node.key")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	pem, err := os.ReadFile("/tls/ca.crt")
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid benchmark CA")
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: roots, ClientCAs: roots,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13}
}

func TestNetworkNode(t *testing.T) {
	role := os.Getenv("EAC_BENCH_ROLE")
	if role == "" {
		t.Skip("launched by distributed-test")
	}
	cfg := benchTLS(t)
	var handler http.Handler
	switch role {
	case "mock":
		handler = mockHandler(new(atomic.Int32))
	case "gateway":
		profile := replicaConfig{Endpoint: mockURL, Schema: networkSchema(t),
			Accounts: map[string]ticket.Account{"desk": {Token: iam.ID(), Project: "it", Write: true}}}
		handler = replicaHandler(t, profile, cfg.Clone())
	default:
		t.Fatal("unknown benchmark role")
	}
	server := http.Server{Addr: ":8443", TLSConfig: cfg, Handler: handler, ReadHeaderTimeout: 4 * time.Second}
	t.Fatal(server.ListenAndServeTLS("", ""))
}

func remoteWrites(t *testing.T, c *http.Client) int32 {
	resp, err := c.Get(mockURL + "/writes")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var n int32
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&n) != nil {
		t.Fatal("missing write counter")
	}
	return n
}

func probeNodes(t *testing.T, c *http.Client, nodes []string) {
	for _, node := range nodes {
		deadline := time.Now().Add(30 * time.Second)
		for {
			resp, err := c.Get(node + "/readyz")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s not ready: %v", node, err)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	if remoteWrites(t, c) != 0 {
		t.Fatal("mock is not empty")
	}
}
