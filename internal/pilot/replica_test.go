package pilot

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/redis/go-redis/v9"
)

type replicaConfig struct {
	Endpoint, Schema string
	Certificate      []byte
	Accounts         map[string]ticket.Account
}

// Inherit an already-bound loopback socket so other processes cannot race startup.
func (cfg replicaConfig) start(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	file, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCapacityChild$")
	cmd.ExtraFiles = []*os.File{file}
	cmd.Env = append(os.Environ(), "EAC_CAPACITY_CHILD=1")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { input.Close(); _ = cmd.Wait() })
	if err = json.NewEncoder(input).Encode(cfg); err != nil {
		t.Fatal(err)
	}
	return "http://" + ln.Addr().String()
}

// The timing trailer exists only in the isolated benchmark binary.
type upstreamTime struct{}
type measuredBackend struct{ *Backend }

func (b measuredBackend) Execute(req *http.Request) (*http.Response, error) {
	total := req.Context().Value(upstreamTime{}).(*time.Duration)
	start := time.Now()
	res, err := b.Backend.Execute(req)
	*total += time.Since(start)
	return res, err
}
func TestCapacityChild(t *testing.T) {
	if os.Getenv("EAC_CAPACITY_CHILD") != "1" {
		t.Skip("started by capacity harness")
	}
	var cfg replicaConfig
	if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(cfg.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	backend := &Backend{Environment: "test", Zone: "test", Endpoint: cfg.Endpoint, Writes: true, client: &http.Client{
		Timeout: 4 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 32, MaxIdleConnsPerHost: 32, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}},
	}}
	opts, err := pgxpool.ParseConfig(os.Getenv("EAC_TEST_DATABASE"))
	if err != nil {
		t.Fatal("invalid database configuration")
	}
	opts.ConnConfig.RuntimeParams["search_path"] = cfg.Schema
	db, err := pgxpool.NewWithConfig(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cache := redis.NewClient(&redis.Options{Addr: os.Getenv("EAC_TEST_REDIS")})
	defer cache.Close()
	// Only the child process trusts the mock's certificate for online probes.
	keyClient = backend.client
	app := &App{Strict: true, Epoch: "capacity", IDP: cfg.Endpoint, DB: db, Cache: cache, Backend: backend, Transport: measuredBackend{backend}, Accounts: cfg.Accounts}
	handler := app.Handler(t.TempDir())
	file := os.NewFile(3, "listener")
	ln, err := net.FileListener(file)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	server := http.Server{ReadHeaderTimeout: time.Second * 4, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var upstream time.Duration
		w.Header().Add("Trailer", "X-Platform-Ns")
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), upstreamTime{}, &upstream)))
		if upstream > 0 {
			w.Header().Set("X-Platform-Ns", strconv.FormatInt(int64(time.Since(start)-upstream), 10))
		}
	})}
	if err := server.Serve(ln); err != nil {
		t.Fatal(err)
	}
}
