package pilot

import (
	"context"
	"sync"
	"time"
)

const (
	maxReadWaiters = 16
	maxReadWait    = 200 * time.Millisecond
)

type slots struct {
	sync.Mutex
	total   int
	waiting int
	changed chan struct{}
	counts  map[string]int
}

func (s *slots) takeLocked(id, key string) bool {
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	if s.total >= 32 || s.counts[id] >= 12 || s.counts[key] >= 24 {
		return false
	}
	s.total++
	s.counts[id]++
	s.counts[key]++
	return true
}
func (s *slots) release(id, key string) {
	s.Lock()
	defer s.Unlock()
	s.total--
	s.counts[id]--
	s.counts[key]--
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// Limit memory and wakeups independently from the active connector slots.
func (s *slots) waitWindow(ctx context.Context, delay time.Duration) error {
	s.Lock()
	if s.waiting >= maxReadWaiters {
		s.Unlock()
		return limited
	}
	s.waiting++
	s.Unlock()
	defer func() { s.Lock(); s.waiting--; s.Unlock() }()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return unavailable
	case <-timer.C:
		return nil
	}
}

// Only synchronous reads can briefly wait. Wakeups never grant capacity;
// the three limits must still hold while the mutex is held.
func (s *slots) acquire(ctx context.Context, id, key string, read bool) error {
	s.Lock()
	defer s.Unlock()
	if ctx.Err() != nil {
		return unavailable
	}
	if s.takeLocked(id, key) {
		return nil
	}
	if !read || s.waiting >= maxReadWaiters {
		return limited
	}
	s.waiting++
	defer func() { s.waiting-- }()
	deadline := time.Now().Add(maxReadWait)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		ch := s.changed
		s.Unlock()
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-ch:
		}
		s.Lock()
		if ctx.Err() != nil {
			return unavailable
		}
		if !time.Now().Before(deadline) {
			return limited
		}
		if s.takeLocked(id, key) {
			return nil
		}
	}
}
