package pilot

import (
	"testing"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestOAApprovalExpiryPreservesDispatchBoundary(t *testing.T) {
	db := isolatedDB(t)
	app := App{DB: db}
	ctx := t.Context()
	for _, test := range []struct{ status, want string }{
		{"PENDING_APPROVAL", "EXPIRED"},
		{"QUEUED", "EXPIRED"},
		{"LEASED", "EXPIRED"},
		{"DISPATCHING", "DISPATCHING"},
		{"UNKNOWN", "UNKNOWN"},
	} {
		t.Run(test.status, func(t *testing.T) {
			id := iam.ID()
			_, err := db.Exec(ctx, `INSERT INTO calls(id,instance,status,expires)
 VALUES($1,'employee',$2,now()-interval '1 second')`, id, test.status)
			if err != nil {
				t.Fatal(err)
			}
			status, err := app.oaApprovalSnapshot(ctx, id, "employee")
			if err != nil || status["status"] != test.want {
				t.Fatalf("expired %s: got %v, %v", test.status, status, err)
			}
		})
	}
}
