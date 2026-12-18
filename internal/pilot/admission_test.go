package pilot

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jhzhfree/eac/internal/iam"
	"github.com/redis/go-redis/v9"
)

func TestWindowWaitBounded(t *testing.T) {
	var s slots
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.waitWindow(ctx, time.Second); err != unavailable || s.waiting != 0 {
		t.Fatal("cancelled read kept queue position", err)
	}
	s.waiting = maxReadWaiters
	if err := s.waitWindow(t.Context(), time.Second); err != limited || s.waiting != maxReadWaiters {
		t.Fatal("queue overflow", err)
	}
	s.waiting = 0
	if err := s.waitWindow(t.Context(), time.Millisecond); err != nil || s.waiting != 0 {
		t.Fatal("queue leaked", err)
	}
}

func TestReadSlotBounded(t *testing.T) {
	var s slots
	ctx := t.Context()
	for range 12 {
		if err := s.acquire(ctx, "agent", "tool", false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.acquire(ctx, "agent", "tool", false); err != limited {
		t.Fatal("overloaded write", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.acquire(cancelled, "agent", "tool", true); err != unavailable {
		t.Fatal("cancel", err)
	}
	if err := s.acquire(ctx, "agent", "tool", true); err != limited {
		t.Fatal("timeout", err)
	}
	time.AfterFunc(time.Millisecond, func() { s.release("agent", "tool") })
	if err := s.acquire(ctx, "agent", "tool", true); err != nil {
		t.Fatal(err)
	}
	s.Lock()
	defer s.Unlock()
	if s.waiting != 0 || s.total != 12 {
		t.Fatal("slot leaked")
	}
}

func TestQuotaBoundarySignal(t *testing.T) {
	addr := os.Getenv("EAC_TEST_REDIS")
	if addr == "" {
		t.Skip("requires isolated Redis")
	}
	c := redis.NewClient(&redis.Options{Addr: addr})
	keys := []string{iam.ID(), iam.ID(), iam.ID()}
	for _, test := range []struct {
		limits []any
		tool   bool
	}{
		{[]any{0, 160, 320}, false}, {[]any{500, 0, 320}, false}, {[]any{500, 160, 0}, true},
	} {
		n, err := quotaScript.Run(t.Context(), c, keys, test.limits...).Int()
		if err != nil || n > 0 || n < -1000000 || (n < 0) != test.tool {
			t.Fatal(n, err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := (&App{Cache: c}).admit(t.Context(), "test", "list", true); err != unavailable {
		t.Fatal(err)
	}
}
