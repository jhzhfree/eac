package pilot

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jhzhfree/eac/internal/iam"
)

// TestQueueElection stays connected across both transitions. Each phase
// checks the actual writable server and the previous phase's committed data.
func TestQueueElection(t *testing.T) {
	dsn := os.Getenv("EAC_TEST_ELECTION")
	if dsn == "" {
		t.Skip("requires tests/standard/queue-ha.sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 240*time.Second)
	defer cancel()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("dsn")
	}
	defer db.Close()
	if _, e = db.Exec(ctx, leaseSchema); e != nil {
		t.Fatal("schema", e)
	}
	key := t.TempDir() + "/key"
	if os.WriteFile(key, []byte(iam.ID()), 0600) != nil {
		t.Fatal("key")
	}
	t.Setenv("EAC_LEASE_MODE", "postgres")
	t.Setenv("EAC_LEASE_STRICT_SYNC", "true")
	t.Setenv("EAC_LEASE_KEY_FILE", key)
	a := App{DB: db, Backend: &Backend{Environment: "test", Zone: "local"}, bao: &baoClient{}}
	closeQueue, e := a.ConfigureLeaseQueue()
	defer closeQueue()
	if e != nil {
		t.Fatal(e)
	}
	q := a.bao.database
	for phase, name := range []string{"queue-a", "successor", "queue-a"} {
		for {
			if ctx.Err() != nil {
				t.Fatal("role timeout", phase)
			}
			var count int
			var host string
			limit, stop := context.WithTimeout(ctx, 5*time.Second)
			e = q.db.QueryRow(limit, `SELECT host(inet_server_addr()),count(*) FROM eac_lease WHERE scope=$1`, q.scope).Scan(&host, &count)
			stop()
			if e != nil {
				time.Sleep(time.Second)
				continue
			}
			if name == "successor" && (host == os.Getenv("ADDRESS_b") || host == os.Getenv("ADDRESS_c")) || name == "queue-a" && (host == os.Getenv("ADDRESS_a") || phase == 2 && host != os.Getenv("ADDRESS_b") && host != os.Getenv("ADDRESS_c")) {
				t.Log("writable host", host)
				if count != phase {
					t.Fatal("lost records", count, phase)
				}
				break
			}
			time.Sleep(time.Second)
		}
		tx, e := q.begin(ctx, true)
		if e != nil {
			t.Fatal(e)
		}
		ok, e := q.insert(ctx, tx, iam.ID(), iam.ID())
		if e != nil || !ok || tx.Commit(ctx) != nil {
			tx.Rollback(ctx)
			t.Fatal("write", e)
		}
		t.Log("committed", name, phase)
	}
}
