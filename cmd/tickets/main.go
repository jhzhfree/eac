package main

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/ticket"
	"log"
	"os"
)

func main() {
	ctx := context.Background()
	db, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("database configuration")
	}
	defer db.Close()
	var accounts map[string]ticket.Account
	if json.Unmarshal([]byte(os.Getenv("ACCOUNTS")), &accounts) != nil || len(accounts) == 0 {
		log.Fatal("accounts configuration")
	}
	if _, err = db.Exec(ctx, ticket.Schema); err != nil {
		log.Fatal("ticket migration")
	}
	log.Fatal(ticket.Server(ticket.Service{DB: db, Accounts: accounts}).ListenAndServe())
}
