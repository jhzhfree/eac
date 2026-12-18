package pilot

import "sync"

type slots struct {
	sync.Mutex
	total  int
	counts map[string]int
}

func (s *slots) take(id, key string) bool {
	s.Lock()
	defer s.Unlock()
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
}
