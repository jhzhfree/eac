// Package ticket implements the pilot ITSM wire contract.
package ticket

import (
	"crypto/subtle"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type Item struct {
	ID        int64  `json:"ticketId"`
	Project   string `json:"project"`
	Title     string `json:"title"`
	Requester string `json:"requester"`
}
type Account struct {
	Token, Project string
	Write          bool
}
type Service struct {
	DB       *pgxpool.Pool
	Accounts map[string]Account
}

var Code = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

func ValidTitle(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 240 }

const Schema = `CREATE TABLE IF NOT EXISTS tickets(
 id bigint generated always as identity primary key,
 project text not null, requester text not null,title text not null,
 account text not null, request_id text not null,created_at timestamptz default now(),
 unique(account,request_id))`

func (s Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.Header.Get("X-Account")
	a, ok := s.Accounts[name]
	if !ok || len(a.Token) < 32 || subtle.ConstantTimeCompare([]byte("Bearer "+a.Token), []byte(r.Header.Get("Authorization"))) != 1 {
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/health" && r.Method == "GET" {
		if s.DB.Ping(ctx) != nil {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]bool{"idempotent": true, "write": a.Write})
		return
	}
	if r.URL.Path != "/tickets" {
		w.WriteHeader(404)
		return
	}
	var out []Item = []Item{}
	switch r.Method {
	case "GET":
		q := r.URL.Query()
		if q.Get("project") != a.Project || !Code.MatchString(q.Get("requester")) {
			w.WriteHeader(403)
			return
		}
		rows, err := s.DB.Query(ctx, "SELECT id,project,title,requester FROM tickets WHERE project=$1 AND requester=$2 AND ($3='' OR request_id=$3) AND account=$4 ORDER BY id DESC LIMIT 51", a.Project, q.Get("requester"), q.Get("requestId"), name)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var x Item
			if rows.Scan(&x.ID, &x.Project, &x.Title, &x.Requester) != nil {
				w.WriteHeader(503)
				return
			}
			out = append(out, x)
		}
		if rows.Err() != nil {
			w.WriteHeader(503)
			return
		}
	case "POST":
		var x Item
		key := r.Header.Get("Idempotency-Key")
		if !a.Write {
			w.WriteHeader(403)
			return
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&x) != nil || !ValidTitle(x.Title) || !Code.MatchString(x.Requester) || x.Project != a.Project || !Code.MatchString(key) {
			w.WriteHeader(400)
			return
		}
		var original Item
		err := s.DB.QueryRow(ctx, `INSERT INTO tickets(project,title,requester,account,request_id) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(account,request_id) DO UPDATE SET request_id=excluded.request_id RETURNING id,project,title,requester`, x.Project, x.Title, x.Requester, name, key).Scan(&original.ID, &original.Project, &original.Title, &original.Requester)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if original.Project != x.Project || original.Title != x.Title || original.Requester != x.Requester {
			w.WriteHeader(409)
			return
		}
		out = append(out, original)
	default:
		w.WriteHeader(405)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
func Server(handler http.Handler) *http.Server {
	return &http.Server{Addr: ":8080", Handler: handler, ReadTimeout: 8 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
}
