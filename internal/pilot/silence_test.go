package pilot

import (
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
