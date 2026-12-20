package main

import (
	"crypto/tls"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jhzhfree/eac/internal/gitlab"
)

func main() {
	config := flag.String("config", "", "adapter configuration JSON file")
	listen := flag.String("listen", "127.0.0.1:9443", "HTTPS listen address")
	cert := flag.String("tls-cert", "", "server TLS certificate file")
	key := flag.String("tls-key", "", "server TLS private key file")
	flag.Parse()
	if *config == "" || *cert == "" || *key == "" {
		log.Fatal("set -config, -tls-cert and -tls-key")
	}
	var cfg gitlab.Config
	data, err := os.ReadFile(*config)
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		log.Fatal("cannot load GitLab adapter configuration")
	}
	handler, err := gitlab.NewHandler(cfg)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{
		Addr: *listen, Handler: handler,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 3 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	log.Fatal(server.ListenAndServeTLS(*cert, *key))
}
