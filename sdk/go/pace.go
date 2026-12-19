package eac

import (
	"context"
	"errors"

	"time"
)

// Window bounds admissions in every rolling interval, including across seconds.
type Window struct {
	Duration time.Duration
	Limit    int
}

// Pacer is a local, concurrency-safe admission control for a shared caller
// budget. Share one pointer among producers. It never retries a business call.
type Pacer struct {
	turn    chan struct{}
	windows []Window
	starts  []time.Time
	next    int
}

// NewPacer accepts up to eight overlapping windows. The longest history
// retained is the largest request limit, irrespective of the caller count.
func NewPacer(windows ...Window) (*Pacer, error) {
	invalid := errors.New("INVALID_RATE_LIMIT")
	if len(windows) == 0 || len(windows) > 8 {
		return nil, invalid
	}
	size := 0
	for _, w := range windows {
		if w.Duration <= 0 || w.Limit < 1 || w.Limit > 65536 {
			return nil, invalid
		}
		size = max(size, w.Limit)
	}
	return &Pacer{turn: make(chan struct{}, 1), windows: append([]Window(nil), windows...), starts: make([]time.Time, size)}, nil
}

// reserve is called by the current turn holder. Denial does not consume a future permit.
func (p *Pacer) reserve(now time.Time) time.Duration {
	var delay time.Duration
	for _, w := range p.windows {
		n := len(p.starts)
		oldest := p.starts[(p.next+n-w.Limit)%n]
		if !oldest.IsZero() {
			delay = max(delay, w.Duration-now.Sub(oldest))
		}
	}
	if delay == 0 {
		p.starts[p.next] = now
		p.next = (p.next + 1) % len(p.starts)
	}
	return delay
}

// Wait admits one request or returns the context error. Use the same bounded
// context for Wait and Client.Call to include queueing in the caller budget.
func (p *Pacer) Wait(ctx context.Context) error {
	if p == nil || len(p.starts) == 0 {
		return errors.New("INVALID_RATE_LIMIT")
	}
	// Queue behind one timer owner. Racing every waiter on the same
	// window boundary lets a busy producer repeatedly overtake others.
	select {
	case p.turn <- struct{}{}:
		defer func() { <-p.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		delay := p.reserve(time.Now())
		if delay == 0 {
			return nil
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
