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
	a.Backend = &Backend{Environment: "test"}
	if a.RegisterAlertmanager("http://alertmanager:9093", "", "") != nil {
		t.Fatal("config")
	}
	operator := Actor{"ops", "operator"}
	post := func(body string) (M, error) {
		return a.silences(httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(t.Context()), operator)
	}
	created, err := post(`{"alert":"EACDeliveryBlocked","minutes":5,"reason":"maintenance"}`)
	if err != nil {
		t.Fatal("create", err)
	}
	list, err := a.silences(httptest.NewRequest("GET", "/", nil), Actor{"audit", "auditor"})
	if err != nil || len(list["items"].([]M)) != 1 {
		t.Fatal("list", err, list)
	}
	if _, err = post(`{"id":"` + created["id"].(string) + `","reason":"done"}`); err != nil {
		t.Fatal("expire", err)
	}
	t.Log("silence created, listed and expired")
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
	mux.HandleFunc("POST /slack", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Attachments []struct {
				Text string `json:"text"`
			} `json:"attachments"`
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil {
			w.WriteHeader(400)
			return
		}
		if len(payload.Attachments) != 1 {
			w.WriteHeader(400)
			return
		}
		if status, alert, ok := strings.Cut(payload.Attachments[0].Text, " "); ok && alert == "EACLeaseUnhealthy" {
			select {
			case events <- "slack-" + status:
			default:
			}
		}
		w.Write([]byte("ok"))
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
				seen := map[string]bool{}
				deadline := time.After(105 * time.Second)
			wait:
				for {
					select {
					case got := <-events:
						seen[got] = true
						if seen[want] && seen["slack-"+want] {
							t.Log("alertmanager", got)
							break wait
						}
					case <-deadline:
						t.Fatal("missing", want, seen)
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

func TestSilenceCluster(t *testing.T) {
	if os.Getenv("EAC_TEST_ALERT_HA") != "1" {
		t.Skip("requires metrics.sh HA mode")
	}
	a := App{DB: isolatedDB(t), Backend: &Backend{Environment: "test"}}
	if a.RegisterAlertmanager("http://alertmanager:9093,http://alertmanager-b:9093,http://alertmanager-c:9093", "", "") != nil {
		t.Fatal("config")
	}
	wait := func(count, items int, synced bool) {
		t.Helper()
		var list M
		for range 55 {
			list, _ = a.silences(httptest.NewRequest("GET", "/", nil), Actor{"audit", "auditor"})
			if list["reachable"] == count && list["synced"] == synced && len(list["items"].([]M)) == items {
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatal("cluster timeout", list)
	}
	post := func(body string) M {
		out, e := a.silences(httptest.NewRequest("POST", "/", strings.NewReader(body)), Actor{"ops", "operator"})
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	wait(3, 0, true)
	row := post(`{"alert":"EACDeliveryBlocked","minutes":5,"reason":"maintenance"}`)
	wait(3, 1, true)
	t.Log("replicated silence")
	wait(2, 1, false)
	post(`{"id":"` + row["id"].(string) + `","reason":"done"}`)
	wait(2, 0, false)
	if os.Getenv("EAC_TEST_REJOIN") == "1" {
		next := post(`{"alert":"EACScrapeDown","minutes":5,"reason":"offline maintenance"}`)
		wait(2, 1, false)
		t.Log("offline changes")
		wait(3, 1, true)
		// Require the new ID, then check expiration propagates after rejoin.
		post(`{"id":"` + next["id"].(string) + `","reason":"rejoined"}`)
		wait(3, 0, true)
		t.Log("rejoined with no resurrected silence")
	}
}
