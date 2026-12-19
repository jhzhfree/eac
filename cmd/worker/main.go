// Command worker runs a single outbound-only EAC zone executor.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jhzhfree/eac/internal/pilot"
	"github.com/jhzhfree/eac/internal/zone"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	b := &pilot.Backend{Endpoint: os.Getenv("BACKEND"), Environment: os.Getenv("ENVIRONMENT"), Zone: os.Getenv("ZONE"), Network: os.Getenv("NETWORK"), Writes: os.Getenv("ENABLE_WRITES") == "yes"}
	a := pilot.App{CredentialDir: os.Getenv("REST_CREDENTIAL_DIR"), Backend: b}
	if (b.Endpoint != "" || os.Getenv("REST_CONNECTORS") == "" && os.Getenv("MCP_SOURCES") == "") && (b.Init() != nil || json.Unmarshal([]byte(os.Getenv("ACCOUNTS")), &a.Accounts) != nil || len(a.Accounts) == 0) {
		log.Fatal("invalid worker profile")
	}
	if raw := os.Getenv("REST_CONNECTORS"); raw != "" && a.RegisterREST(raw, os.Getenv("REST_SECRETS")) != nil {
		log.Fatal("invalid worker REST configuration")
	}
	if raw := os.Getenv("MCP_SOURCES"); raw != "" && a.RegisterSources(raw) != nil {
		log.Fatal("invalid worker MCP configuration")
	}
	if raw := os.Getenv("EAC_BAO"); raw != "" && a.RegisterBao(raw) != nil {
		log.Fatal("invalid OpenBao configuration")
	}
	if len(os.Args) == 2 && os.Args[1] == "profile" {
		fmt.Println(a.WorkerProfile())
		return
	}
	closeQueue, queueErr := a.ConfigureLeaseQueue()
	if queueErr != nil {
		log.Fatal("lease queue unavailable")
	}
	defer closeQueue()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	finished := make(chan struct{})
	go func() { defer close(finished); a.RunLeaseCleanup(ctx) }()
	defer func() { stop(); <-finished }()
	binding := zone.Binding{Tenant: os.Getenv("TENANT"), Zone: b.Zone, Environment: b.Environment, Profile: a.WorkerProfile()}
	if err := zone.Run(ctx, os.Getenv("WORKER_DIR"), os.Getenv("GATEWAY"), binding, a.ExecuteWorker); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal("worker startup failed")
	}
}
