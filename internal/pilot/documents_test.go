package pilot

import (
	"bytes"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/iam"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

const sourceConfig = `{"inventory":{"system":"assets","endpoint":"https://docs.example","network":"10.0.0.0/8","path":"/assets.json","operations":["lookup"]}}`

func TestDocumentAllowlist(t *testing.T) {
	a := App{Backend: &Backend{Zone: "local", Environment: "test", Writes: true}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil {
		t.Fatal("REST")
	}
	for _, pair := range [][2]string{{"https:", "http:"}, {"/assets.json", "//host"}, {"/assets.json", "/../file"}, {"/assets.json", "/%2e%2e"}, {"/assets.json", "/file?q"}, {"10.0.0.0/8", "invalid"}, {"docs.example", "user@docs.example"}} {
		if a.RegisterDocuments(strings.Replace(sourceConfig, pair[0], pair[1], 1)) == nil {
			t.Fatal(pair)
		}
	}
	if a.RegisterDocuments(sourceConfig) != nil {
		t.Fatal("configuration")
	}
	d := a.documents["inventory"]
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Redirect(w, r, "/other", 302) }))
	defer srv.Close()
	d.backend.Endpoint = srv.URL
	d.backend.client.Transport = srv.Client().Transport
	a.Users = map[string]string{"scoped": "author@other"}
	for _, test := range []struct {
		actor string
		body  string
	}{
		{"scoped", `{"Remote":"inventory","System":"assets","OperationID":"lookup"}`},
		{"author", `{"Remote":"inventory","System":"assets","OperationID":"edit"}`},
		{"author", `{"Remote":"inventory","System":"assets","OperationID":"lookup","Document":"mixed"}`},
	} {
		if _, e := a.importAPI(httptest.NewRequest("POST", "/admin/v1/imports", strings.NewReader(test.body)), Actor{test.actor, "author"}); e != denied {
			t.Fatal(e)
		}
	}
	if calls.Load() != 0 || d.fetch(t.Context(), &importRequest{}) != unavailable || calls.Load() != 1 {
		t.Fatal("unexpected fetch")
	}
}
func TestRemoteDrift(t *testing.T) {
	ctx := t.Context()
	db := isolatedDB(t)
	key := iam.ID()
	a := App{DB: db, Backend: &Backend{Zone: "local", Environment: "test", Writes: true}, Operators: map[string]Actor{key: {"author", "author"}}}
	if a.RegisterREST(assetProfile, `{"assetKey":"`+iam.ID()+`"}`) != nil || a.RegisterDocuments(sourceConfig) != nil {
		t.Fatal("setup")
	}
	s, e := a.state(ctx)
	if e != nil {
		t.Fatal(e)
	}
	s.Systems["assets"] = System{Code: "assets", Zone: "local", Environment: "test"}
	if _, e = db.Exec(ctx, "UPDATE control SET data=$1", s); e != nil {
		t.Fatal(e)
	}
	var mode atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/assets.json" {
			t.Error("path")
		}
		doc := assetDoc
		switch mode.Load() {
		case 1:
			doc = "  " + assetDoc
		case 2:
			w.WriteHeader(503)
			return
		case 3:
			doc = strings.Replace(doc, "label", "title", 1)
		}
		w.Write([]byte(doc))
	}))
	defer srv.Close()
	d := a.documents["inventory"]
	d.backend.Endpoint = srv.URL
	d.backend.client.Transport = srv.Client().Transport
	keyForAuthor := key
	handler := a.Handler(t.TempDir())
	submit := func(path string, version int, want int) {
		t.Helper()
		raw, _ := json.Marshal(M{"Remote": "inventory", "System": "assets", "OperationID": "lookup", "Service": "inventory", "Version": version})
		req := httptest.NewRequest("POST", "/admin/v1/imports"+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
	submit("/operations", 0, 200)
	submit("", 0, 201)
	s, e = a.state(ctx)
	if e != nil || len(s.Releases) != 1 {
		t.Fatal(e)
	}
	for id, r := range s.Releases {
		if !a.current(&s, r) || r.Remote != "inventory" {
			t.Fatal("pin")
		}
		mode.Store(1)
		if e := a.verifyDocument(ctx, r); e != nil {
			t.Fatal("format", e)
		}
		mode.Store(2)
		if e := a.checkWriteSupport(ctx, Actor{"review", "reviewer"}, Command{Action: "approve", ID: id}); e != unavailable {
			t.Fatal("outage", e)
		}
		mode.Store(3)
		a.scanDocuments(ctx, s)
		after, e := a.state(ctx)
		if e != nil || after.Releases[id].Status != "quarantined" || after.Version != 2 {
			t.Fatal("drift", e)
		}
		checkNotice(t, &a, handler, keyForAuthor)
		mode.Store(0)
		submit("", 2, 201)
		after, e = a.state(ctx)
		if e != nil || len(after.Releases) != 2 || after.Releases[id].Status != "quarantined" {
			t.Fatal("reimport")
		}
		for key, rel := range after.Releases {
			if rel.Status != "pending" {
				continue
			}
			rel.Status = "approved"
			after.Releases[key] = rel
			after.Active[rel.key()] = key
			if _, e = db.Exec(ctx, "INSERT INTO calls(id,revision,status) VALUES('waiting',$1,'PENDING_APPROVAL'),('done',$1,'SUCCESS')", key); e != nil {
				t.Fatal(e)
			}
			if _, e = db.Exec(ctx, "UPDATE control SET data=$1", after); e != nil {
				t.Fatal(e)
			}
			mode.Store(3)
			a.scanDocuments(ctx, after)
			final, e := a.state(ctx)
			if e != nil || final.live(final.Releases[key], "agent") || final.Releases[key].Status != "quarantined" {
				t.Fatal("active drift")
			}
			report := final.Drifts[key]
			if !report.Impact.Active || report.Impact.OpenCalls == nil || *report.Impact.OpenCalls != 1 || report.Total != 2 || report.Risk != "breaking" {
				t.Fatal(report)
			}
			var logged string
			if e = db.QueryRow(ctx, "SELECT detail->'analysis'->>'risk' FROM events WHERE action='openapi.drift' AND target=$1", key).Scan(&logged); e != nil || logged != report.Risk {
				t.Fatal("audit", e)
			}
			req := httptest.NewRequest("GET", "/admin/v1/state", nil)
			req.Header.Set("Authorization", "Bearer "+keyForAuthor)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"analysis":`) || strings.Contains(rec.Body.String(), `"drifts":`) {
				t.Fatal("review", rec.Code)
			}
		}
	}
}

func TestRemoteYAML(t *testing.T) {
	a := App{Backend: &Backend{Zone: "branch", Environment: "test", Writes: true}}
	read := func(name string) string {
		v, e := os.ReadFile("../../examples/assets/" + name)
		if e != nil {
			t.Fatal(e)
		}
		return string(v)
	}
	if e := a.RegisterREST(read("branch.json"), `{"assetKey":"`+iam.ID()+`","branchKey":"`+iam.ID()+`"}`); e != nil {
		t.Fatal(e)
	}
	if e := a.RegisterDocuments(`{"source":{"system":"assets","endpoint":"https://docs.example","network":"10.0.0.0/8","path":"/api","operations":["maintain"],"references":{"models.yaml":"/models"}}}`); e != nil {
		t.Fatal(e)
	}
	root, models := read("combined.yaml"), read("models.yaml")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			w.Write([]byte(root))
		case "/models":
			w.Write([]byte(models))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	d := a.documents["source"]
	d.backend.Endpoint = srv.URL
	d.backend.client.Transport = srv.Client().Transport
	in := importRequest{Dynamic: true, System: "assets", Service: "inventory", OperationID: "maintain"}
	if e := d.fetch(t.Context(), &in); e != nil {
		t.Fatal(e)
	}
	m, e := parseDocument(in)
	if e != nil || m.Contract == nil {
		t.Fatal(e)
	}
	m.Remote, m.OriginPin = "source", digest(d)
	if e = a.verifyDocument(t.Context(), Release{Manifest: m}); e != nil {
		t.Fatal(e)
	}
}
