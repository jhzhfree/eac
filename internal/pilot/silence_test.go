package pilot

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSilenceGuard(t *testing.T) {
	a := App{Backend: &Backend{Environment: "prod"}, Users: map[string]string{"local": "operator@assets"}}
	if a.RegisterAlertmanager("http://alertmanager:9093", "", "") == nil {
		t.Fatal("plaintext management")
	}
	a.Backend.Environment = "test"
	if a.RegisterAlertmanager("http://alertmanager:9093", "", "") != nil {
		t.Fatal("fixture")
	}
	for _, u := range []Actor{{"local", "operator"}, {"audit", "auditor"}, {"user", "author"}} {
		if _, e := a.silences(httptest.NewRequest("POST", "/", nil), u); e != denied {
			t.Fatal("scope", e)
		}
	}
	for _, body := range []string{`{"alert":".*","minutes":1,"reason":"x"}`, `{"alert":"EACScrapeDown","minutes":121,"reason":"x"}`, `{"alert":"EACScrapeDown","minutes":10,"reason":""}`} {
		if _, e := a.silences(httptest.NewRequest("POST", "/", strings.NewReader(body)), Actor{"ops", "operator"}); e != invalid {
			t.Fatal("unsafe silence", e)
		}
	}
	s := silence{ID: strings.Repeat("a", 36), Creator: "eac/user", Ends: time.Now().Add(time.Hour), Matchers: []silenceMatcher{{"job", "eac", false, true}, {"alertname", "EACLeaseUnhealthy", false, true}}}
	if s.managed() == "" {
		t.Fatal("managed")
	}
	s.Matchers[0].Regex = true
	if s.managed() != "" {
		t.Fatal("regex")
	}
}

func TestSilenceDivergence(t *testing.T) {
	a := App{Backend: &Backend{Environment: "test"}}
	const endpoint = "http://alertmanager:9093"
	for _, raw := range []string{endpoint + "," + endpoint, endpoint + "," + endpoint + "," + endpoint, endpoint + ",http://alertmanager-b:9093,http://other:9093"} {
		if a.RegisterAlertmanager(raw, "", "") == nil {
			t.Fatal("invalid peer list")
		}
	}
	if a.RegisterAlertmanager(endpoint+",http://alertmanager-b:9093,http://alertmanager-c:9093", "", "") != nil {
		t.Fatal("peers")
	}
	until := time.Now().Add(time.Hour)
	for i, c := range append([]*alertClient{a.manager}, a.manager.peers...) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Query().Get("filter") != "job=eac" {
				t.Error("unexpected request")
			}
			row := silence{ID: strings.Repeat("a", 36), Creator: "eac/user", Ends: until, Matchers: []silenceMatcher{{"job", "eac", false, true}, {"alertname", "EACLeaseUnhealthy", false, true}}}
			if i == 2 {
				row.Comment = "different"
			}
			write(w, 200, []silence{row})
		}))
		t.Cleanup(srv.Close)
		c.backend.Endpoint = srv.URL
	}
	v := a.manager.view(t.Context())
	if v.synced || !v.divergent[strings.Repeat("a", 36)] || v.copies[strings.Repeat("a", 36)] != 3 || v.reachable != 3 || len(v.rows) != 1 {
		t.Fatal("divergence hidden")
	}
}
