package eac

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestRollingBurst(t *testing.T) {
	if _, err := NewPacer(Window{}); err == nil {
		t.Fatal("invalid window")
	}
	p, err := NewPacer(Window{time.Second, 3}, Window{10 * time.Millisecond, 2})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(0, 0)
	for _, tt := range []struct{ at, want int }{{0, 0}, {1, 0}, {2, 8}, {10, 0}, {11, 989}, {999, 1}, {1000, 0}, {1001, 0}, {1002, 8}} {
		if d := p.reserve(now.Add(time.Duration(tt.at) * time.Millisecond)); d != time.Duration(tt.want)*time.Millisecond {
			t.Fatal(tt, d)
		}
	}
}

func TestPacerCancellation(t *testing.T) {
	p, _ := NewPacer(Window{time.Hour, 1})
	if err := p.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.Wait(ctx); err != context.DeadlineExceeded {
				t.Errorf("unexpected admission %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestPacerQueuedCancellation(t *testing.T) {
	p, _ := NewPacer(Window{time.Hour, 1})
	p.turn <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := p.Wait(ctx); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	<-p.turn
	next, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := p.Wait(next); err != nil {
		t.Fatal(err)
	}
}
