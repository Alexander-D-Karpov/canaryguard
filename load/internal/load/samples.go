package load

import (
	"slices"
	"sync"
	"time"
)

type samples struct {
	began time.Time

	mu      sync.Mutex
	minutes [][]float64 // миллисекунды
	failed  int
}

func (s *samples) add(took time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	minute := int(time.Since(s.began) / time.Minute)
	for len(s.minutes) <= minute {
		s.minutes = append(s.minutes, nil)
	}
	s.minutes[minute] = append(s.minutes[minute], float64(took.Microseconds())/1000)
}

func (s *samples) fail() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed++
}

type Latency struct {
	Count               int
	P50, P95, P99, Most float64
}

func summarize(values []float64) Latency {
	if len(values) == 0 {
		return Latency{}
	}
	v := slices.Sorted(slices.Values(values))
	at := func(q float64) float64 { return v[min(int(q*float64(len(v))), len(v)-1)] }
	return Latency{len(v), at(0.50), at(0.95), at(0.99), v[len(v)-1]}
}

func (s *samples) total() Latency {
	s.mu.Lock()
	defer s.mu.Unlock()
	return summarize(slices.Concat(s.minutes...))
}

func (s *samples) minute(i int) Latency {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.minutes) {
		return Latency{}
	}
	return summarize(s.minutes[i])
}
