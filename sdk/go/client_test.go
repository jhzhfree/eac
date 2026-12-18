package eac

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestBoundaries(t *testing.T) {
	if _, e := New("http://example.com", "ok", "token", time.Second); e == nil {
		t.Fatal("plaintext")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer s.Close()
	c, _ := New(s.URL, "ok", "test", time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := c.Call(ctx, "rest", "list", map[string]any{}); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
func TestLive(t *testing.T) {
	if os.Getenv("SDK_SERVICE") == "" {
		t.Skip("run make enterprise-sdk")
	}
	for _, p := range []string{"rest", "mcp"} {
		c, e := New("http://127.0.0.1:19090", os.Getenv("SDK_SERVICE"), os.Getenv("SDK_TOKEN"), 4*time.Second)
		if e != nil {
			t.Fatal(e)
		}
		args := map[string]any{"title": "Network support", "key": os.Getenv("SDK_KEY")}
		v, e := c.Call(t.Context(), p, "create", args)
		if e != nil || v.ID != os.Getenv("SDK_ID") || v.TicketID < 1 {
			t.Fatal("replay", e)
		}
		args["title"] = "changed"
		if _, e = c.Call(t.Context(), p, "create", args); e == nil || e.Error() != "IDEMPOTENCY_CONFLICT" {
			t.Fatal("conflict", e)
		}
		c.http.Timeout = time.Nanosecond
		if _, err := c.Call(t.Context(), p, "list", map[string]any{}); err == nil || err.Error() != "TRANSPORT_ERROR" {
			t.Fatal("timeout", err)
		}
		c.http.Timeout = 4 * time.Second
		c.token = "invalid"
		if _, e = c.Call(t.Context(), p, "list", map[string]any{}); e == nil {
			t.Fatal("authentication")
		}
	}
}
