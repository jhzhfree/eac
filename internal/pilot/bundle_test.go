package pilot

import (
	"bytes"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http/httptest"
	"os"
	"testing"
)

func TestBundleAPI(t *testing.T) {
	ctx := t.Context()
	read := func(file string) string {
		v, e := os.ReadFile("../../examples/assets/" + file)
		if e != nil {
			t.Fatal(e)
		}
		return string(v)
	}
	db := isolatedDB(t)
	key := iam.ID()
	a := App{DB: db, Backend: &Backend{Zone: "branch", Environment: "test", Writes: true}, Operators: map[string]Actor{key: {"author", "author"}}}
	if e := a.RegisterREST(read("branch.json"), `{"assetKey":"`+iam.ID()+`","branchKey":"`+iam.ID()+`"}`); e != nil {
		t.Fatal(e)
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	s.Systems["assets"] = System{Code: "assets", Zone: "branch", Environment: "test"}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	handler := a.Handler(t.TempDir())
	submit := func(path string, body M, want int) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/admin/v1/imports"+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
	body := M{"Document": read("combined.yaml"), "OperationID": "maintain", "System": "assets", "Service": "inventory"}
	submit("/operations", body, 200)
	submit("", body, 400)
	body["References"] = M{"models.yaml": read("models.yaml")}
	submit("", body, 201)
	s, e = a.state(ctx)
	if e != nil || s.Version != 1 || len(s.Releases) != 1 || len(s.Active) > 0 {
		t.Fatal("candidate only")
	}
	for _, r := range s.Releases {
		if r.Operation != "submit" || !a.current(&s, r) || r.Contract == nil || r.Status != "pending" {
			t.Fatal("unstable imported release")
		}
	}
}
