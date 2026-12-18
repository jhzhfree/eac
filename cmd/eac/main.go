package main

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/pilot"
	"github.com/jhzhfree/eac/internal/ticket"
	"github.com/jhzhfree/eac/internal/zone"
	"github.com/redis/go-redis/v9"
	"log"
	"os"
	"strings"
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
	db, e := pgxpool.New(ctx, env("DATABASE_URL"))
	if e != nil {
		log.Fatal("bad database URL")
	}
	defer db.Close()
	if _, e = db.Exec(ctx, pilot.Schema+";"+pilot.StandardSchema); e != nil {
		log.Fatal("control schema")
	}
	if _, e = db.Exec(ctx, "UPDATE calls SET status='UNKNOWN' WHERE status='RUNNING'"); e != nil {
		log.Fatal("call recovery")
	}
	cache := redis.NewClient(&redis.Options{Addr: env("CACHE_ADDR"), Password: env("CACHE_PASSWORD")})
	defer cache.Close()
	b := &pilot.Backend{Endpoint: env("BACKEND"), Environment: env("ENVIRONMENT"), Network: env("NETWORK"), Zone: env("ZONE"), Writes: os.Getenv("ENABLE_WRITES") == "yes"}
	if b.Init() != nil {
		log.Fatal("invalid endpoint")
	}
	a := &pilot.App{StorageKey: env("STORAGE_KEY"), DB: db, Cache: cache, Backend: b, Origin: env("ORIGIN"), Issuer: env("ISSUER"), IDP: env("IDP_INTERNAL"), WebSecret: env("WEB_SECRET"), Audience: env("AUDIENCE"), Scope: os.Getenv("REQUIRED_SCOPE"), Operators: map[string]pilot.Actor{}}
	if json.Unmarshal([]byte(env("ACCOUNTS")), &a.Accounts) != nil || json.Unmarshal([]byte(env("USER_ROLES")), &a.Users) != nil {
		log.Fatal("identity configuration")
	}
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
		go func() { log.Fatal(srv.ListenAndServeTLS("", "")) }()
	}
	ctxWorker, stop := context.WithCancel(context.Background())
	defer stop()
	go a.RunJobs(ctxWorker)
	log.Fatal(ticket.Server(a.Handler("/web")).ListenAndServe())
}
