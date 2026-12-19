package pilot

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
)

func TestScrape(t *testing.T) {
	a := App{DB: isolatedDB(t), Strict: true}
	h := a.Handler("")
	key := iam.ID()
	scrape := func(want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/metrics", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, want)
		}
		return w.Body.String()
	}
	scrape(404)
	a.MetricsTokenFile = t.TempDir() + "/token"
	scrape(503)
	save := func(k string) {
		if os.WriteFile(a.MetricsTokenFile, []byte(k), 0600) != nil {
			t.Fatal("write")
		}
	}
	save(iam.ID())
	scrape(401)
	save(key)
	if _, e := a.DB.Exec(t.Context(), `INSERT INTO eac_lease_health(scope,zone,checked,failures,inventory_enabled) VALUES('private','local',now()-interval '70 seconds',3,true)`); e != nil {
		t.Fatal(e)
	}
	body := scrape(200)
	if strings.Contains(body, "private") || strings.Contains(body, key) || !strings.Contains(body, "eac_lease_stale 1") || !strings.Contains(body, "eac_lease_failures 1") {
		t.Fatal("invalid metrics")
	}

	save(iam.ID())
	scrape(401)
}

// TestPrometheusLive runs on the private network in tests/standard/metrics.sh.
func TestPrometheusLive(t *testing.T) {
	if os.Getenv("EAC_TEST_SCRAPE") != "1" {
		t.Skip("requires disposable Prometheus")
	}
	a := App{DB: isolatedDB(t), Strict: true, MetricsTokenFile: "/run/eac/metrics/token"}
	if _, e := a.DB.Exec(t.Context(), `INSERT INTO eac_lease_health(scope,zone,checked,failures,inventory_enabled) VALUES('example','local',now(),3,true)`); e != nil {
		t.Fatal(e)
	}
	listener, e := net.Listen("tcp", ":8080")
	if e != nil {
		t.Fatal(e)
	}
	events := make(chan string, 8)
	mux := http.NewServeMux()
	mux.Handle("/", a.Handler(""))
	mux.HandleFunc("POST /notify", func(w http.ResponseWriter, r *http.Request) {
		key, e := tokenFile("/run/eac/metrics/alerts/token")
		var payload struct {
			Status, Receiver string
			GroupLabels      map[string]string
		}
		if e != nil || bearer(r) != key || json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Receiver != "eac-ops" {
			w.WriteHeader(403)
			return
		}
		if payload.GroupLabels["alertname"] == "EACLeaseUnhealthy" {
			select {
			case events <- payload.Status:
			default:
			}
		}
		w.WriteHeader(204)
	})
	srv := http.Server{Handler: mux, ReadHeaderTimeout: time.Second * 3}
	defer srv.Close()
	go func() { _ = srv.Serve(listener) }()
	client := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	for range 40 {
		time.Sleep(time.Second)
		resp, e := client.Get("http://monitor:9090/api/v1/query?query=eac_lease_failures%3D%3D1")
		if e != nil {
			continue
		}
		var body struct {
			Data struct{ Result []json.RawMessage }
		}
		e = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if e == nil && len(body.Data.Result) == 1 {
			for _, want := range []string{"firing", "resolved"} {
				deadline := time.After(100 * time.Second)
			wait:
				for {
					select {
					case got := <-events:
						if got == want {
							t.Log("alertmanager", got)
							break wait
						}
					case <-deadline:
						t.Fatal("missing", want)
					}
				}
				if want == "firing" {
					if _, e = a.DB.Exec(t.Context(), "DELETE FROM eac_lease_health WHERE scope='example'"); e != nil {
						t.Fatal(e)
					}
				}
			}
			return
		}
	}
	t.Fatal("expected a scraped failing scope")
}
