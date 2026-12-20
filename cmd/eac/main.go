package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/pilot"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/jhzhfree/eac/internal/zone"
	"github.com/redis/go-redis/v9"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func env(k string) string {
	v := os.Getenv(k)
	if v == "" {
		log.Fatal("missing " + k)
	}
	return v
}
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	strict := os.Getenv("ENVIRONMENT") != "test"
	dsn := env("DATABASE_URL")
	if strict {
		url, err := url.Parse(dsn)
		if err != nil || url.Query().Get("sslmode") != "verify-full" || url.Query().Get("target_session_attrs") != "read-write" {
			log.Fatal("verified writable database required")
		}
	}
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		log.Fatal("bad database URL")
	}
	defer db.Close()
	mode := "serve"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	if mode == "migrate" || !strict && mode == "serve" {
		if pilot.Migrate(ctx, db) != nil {
			log.Fatal("schema migration failed")
		}
		if mode == "migrate" {
			return
		}
	}
	if mode != "serve" && mode != "rekey" {
		log.Fatal("unknown command")
	}
	options := &redis.Options{Addr: env("CACHE_ADDR"), Password: env("CACHE_PASSWORD")}
	if strict {
		options.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	cache := redis.NewClient(options)
	defer cache.Close()
	b := &pilot.Backend{Endpoint: os.Getenv("BACKEND"), Environment: env("ENVIRONMENT"), Network: os.Getenv("NETWORK"), Zone: env("ZONE"), Writes: os.Getenv("ENABLE_WRITES") == "yes"}
	if (b.Endpoint != "" || os.Getenv("REST_CONNECTORS") == "" && os.Getenv("MCP_SOURCES") == "") && b.Init() != nil {
		log.Fatal("invalid endpoint")
	}
	a := &pilot.App{CredentialDir: os.Getenv("REST_CREDENTIAL_DIR"), StorageKey: env("STORAGE_KEY"), DB: db, Cache: cache, Backend: b, Origin: env("ORIGIN"), Issuer: env("ISSUER"), IDP: env("IDP_INTERNAL"), WebSecret: env("WEB_SECRET"), Audience: env("AUDIENCE"), Scope: os.Getenv("REQUIRED_SCOPE"), Operators: map[string]pilot.Actor{}}
	if (b.Endpoint != "" && json.Unmarshal([]byte(env("ACCOUNTS")), &a.Accounts) != nil) || json.Unmarshal([]byte(env("USER_ROLES")), &a.Users) != nil {
		log.Fatal("identity configuration")
	}
	if raw := os.Getenv("REST_CONNECTORS"); raw != "" && a.RegisterREST(raw, os.Getenv("REST_SECRETS")) != nil {
		log.Fatal("invalid REST connectors")
	}
	issuer, policyFile := os.Getenv("EAC_OCTOP_JIRA_ISSUER"), os.Getenv("EAC_OCTOP_JIRA_STATUS_SECRET_FILE")
	if issuer != "" || policyFile != "" {
		secret, err := os.ReadFile(policyFile)
		if err != nil || a.RegisterOctopJira(issuer, strings.TrimSpace(string(secret))) != nil {
			log.Fatal("invalid Octop Jira identity configuration")
		}
	}
	oaIssuer, oaPolicy := os.Getenv("EAC_OCTOP_OA_ISSUER"), os.Getenv("EAC_OCTOP_OA_STATUS_SECRET_FILE")
	if oaIssuer != "" || oaPolicy != "" {
		secret, err := os.ReadFile(oaPolicy)
		if err != nil || a.RegisterOctopOA(oaIssuer, strings.TrimSpace(string(secret))) != nil {
			log.Fatal("invalid Octop OA identity configuration")
		}
	}
	qwenPawIssuer, qwenPawPolicy := os.Getenv("EAC_QWENPAW_ISSUER"), os.Getenv("EAC_QWENPAW_STATUS_SECRET_FILE")
	if qwenPawIssuer != "" || qwenPawPolicy != "" {
		secret, err := os.ReadFile(qwenPawPolicy)
		if err != nil || a.RegisterQwenPaw(qwenPawIssuer, strings.TrimSpace(string(secret))) != nil {
			log.Fatal("invalid QwenPaw identity configuration")
		}
	}
	if path := os.Getenv("EAC_REVIEW_POLICY_FILE"); path != "" && a.LoadReviewPolicy(path) != nil {
		log.Fatal("invalid review policy")
	}
	if endpoint := os.Getenv("EAC_ALERTMANAGER_URL"); endpoint != "" {
		if a.RegisterAlertmanager(endpoint, os.Getenv("EAC_ALERTMANAGER_NETWORK"), os.Getenv("EAC_ALERTMANAGER_TOKEN_FILE")) != nil {
			log.Fatal("invalid alertmanager")
		}
	}
	a.MetricsTokenFile = os.Getenv("EAC_METRICS_TOKEN_FILE")
	if raw := os.Getenv("EAC_NOTICE_CHANNELS"); raw != "" && a.RegisterChannels(raw) != nil {
		log.Fatal("invalid notification channels")
	}
	if raw := os.Getenv("EAC_OPENAPI_SOURCES"); raw != "" && a.RegisterDocuments(raw) != nil {
		log.Fatal("invalid OpenAPI sources")
	}
	if raw := os.Getenv("EAC_BAO"); raw != "" && a.RegisterBao(raw) != nil {
		log.Fatal("invalid OpenBao configuration")
	}
	closeQueue, queueErr := a.ConfigureLeaseQueue()
	if queueErr != nil {
		log.Fatal("lease queue unavailable")
	}
	defer closeQueue()
	if raw := os.Getenv("MCP_SOURCES"); raw != "" && a.RegisterSources(raw) != nil {
		log.Fatal("invalid MCP sources")
	}
	if profile := os.Getenv("BUSINESS_OAUTH"); profile != "" {
		if json.Unmarshal([]byte(profile), &a.OAuth) != nil || !a.OAuth.Valid() {
			log.Fatal("invalid business oauth")
		}
		if _, ok := a.Accounts[a.OAuth.Account]; !ok {
			log.Fatal("unregistered account")
		}
	}
	a.Strict = strict
	a.PreviousKey = os.Getenv("PREVIOUS_STORAGE_KEY")
	if len(a.StorageKey) < 32 || a.PreviousKey != "" && len(a.PreviousKey) < 32 {
		log.Fatal("invalid storage keys")
	}
	if mode == "rekey" {
		cursor := ""
		for {
			page, done := context.WithTimeout(context.Background(), 30*time.Second)
			next, err := a.Rekey(page, cursor)
			done()
			if err != nil {
				log.Fatal("key migration stopped")
			}
			if next == "" {
				return
			}
			cursor = next
		}
	}
	if strict {
		a.Epoch, e = pilot.RuntimeEpoch(ctx, db)
		if e != nil {
			log.Fatal("database role or recovery gate")
		}
	}
	if b.Environment == "test" && a.Origin == "http://127.0.0.1:19090" {
		for _, role := range []string{"author", "operator", "reviewer", "auditor", "user"} {
			secret := env("PILOT_" + strings.ToUpper(role))
			if len(secret) < 32 {
				log.Fatal("invalid local credentials")
			}
			a.Operators[secret] = pilot.Actor{ID: role, Role: role}
		}
	} else {
		for _, u := range []string{a.Origin, a.Issuer, a.IDP} {
			if !strings.HasPrefix(u, "https://") {
				log.Fatal("HTTPS required")
			}
		}
	}
	var worker *http.Server
	if dir := os.Getenv("WORKER_DIR"); dir != "" {
		hub, err := zone.LoadHub(dir)
		if err != nil {
			log.Fatal("worker registry")
		}
		if _, overlap := hub.Route(b.Zone); overlap {
			log.Fatal("local zone cannot be remote")
		}
		cfg, err := zone.TLS(dir, true)
		if err != nil {
			log.Fatal("worker TLS")
		}
		a.Hub = hub
		srv := ticket.Server(hub)
		srv.Addr = ":8443"
		srv.TLSConfig = cfg
		worker = srv
	}
	shutdown, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctxWorker, cancelWorker := context.WithCancel(context.Background())
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		finished := make(chan struct{})
		go func() { defer close(finished); a.RunLeaseCleanup(ctxWorker) }()
		maintained := make(chan struct{})
		go func() { defer close(maintained); a.RunMaintenance(ctxWorker) }()
		delivered := make(chan struct{})
		go func() { defer close(delivered); a.RunDeliveries(ctxWorker) }()
		receipts := make(chan struct{})
		go func() { defer close(receipts); a.RunMCPReceipts(ctxWorker) }()
		a.RunJobs(ctxWorker)
		<-receipts
		<-delivered
		<-maintained
		<-finished
	}()
	public := ticket.Server(a.Handler("/web"))
	failure := make(chan error, 2)
	if worker != nil {
		go func() { failure <- worker.ListenAndServeTLS("", "") }()
	}
	go func() {
		if strict {
			public.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13}
			failure <- public.ListenAndServeTLS(env("TLS_CERT"), env("TLS_KEY"))
		} else {
			failure <- public.ListenAndServe()
		}
	}()
	select {
	case <-shutdown.Done():
	case err := <-failure:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("listener unavailable")
		}
	}
	drain, finish := context.WithTimeout(context.Background(), 25*time.Second)
	defer finish()
	cancelWorker()
	if public.Shutdown(drain) != nil {
		log.Print("request drain timeout")
	}
	if worker != nil {
		_ = worker.Shutdown(drain)
	}
	select {
	case <-exited:
	case <-drain.Done():
		log.Print("worker drain timeout")
	}
}
