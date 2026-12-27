package e2e

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/deploy/internal/stand"
)

type record struct {
	mu        sync.Mutex
	after     int64
	ids       []string
	results   []*v1.Run
	files     []*v1.FileAttached
	passed    []string
	failed    map[string]string
	lines     int
	repeats   int
	lag       time.Duration // самое долгое ожидание события, пока запуск шёл
	reconnect int
}

func (r *record) take(m *v1.WatchRunResponse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run := m.GetFinished(); run != nil {
		if len(r.results) == 0 || r.results[len(r.results)-1].GetRevision() < run.GetRevision() {
			r.results = append(r.results, run)
		}
		return
	}
	stored := m.GetEvent()
	if stored.GetPosition() <= r.after {
		r.repeats++
	}
	r.after = stored.GetPosition()
	e := stored.GetEvent()
	r.ids = append(r.ids, e.GetId())
	r.lag = max(r.lag, time.Since(e.GetTime().AsTime()))
	switch {
	case e.GetStepPass() != nil:
		r.passed = append(r.passed, e.GetStepPass().GetStep())
	case e.GetStepFail() != nil:
		r.failed[e.GetStepFail().GetStep()] = e.GetStepFail().GetError()
	case e.GetLogChunk() != nil:
		r.lines++
	case e.GetFileAttached() != nil:
		r.files = append(r.files, e.GetFileAttached())
	}
}

func (r *record) final() *v1.Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.results) == 0 {
		return nil
	}
	return r.results[len(r.results)-1]
}

func (r *record) statuses() (out []v1.RunStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range r.results {
		out = append(out, run.GetStatus())
	}
	return out
}

// follow читает поток в фоне и после обрыва подключается снова, как страница.
// Если dropEvery больше нуля, рвёт связь сам после стольких сообщений.
func follow(ctx context.Context, c *stand.Client, run string, dropEvery int) *record {
	r := &record{failed: map[string]string{}}
	go func() {
		for ctx.Err() == nil {
			n := 0
			r.mu.Lock()
			after := r.after
			r.mu.Unlock()
			err := c.Watch(ctx, run, after, func(m *v1.WatchRunResponse) bool {
				r.take(m)
				n++
				return dropEvery == 0 || n < dropEvery
			})
			if connect.CodeOf(err) == connect.CodeNotFound {
				return
			}
			r.mu.Lock()
			r.reconnect++
			r.mu.Unlock()
			_ = backoff.Sleep(ctx, 300*time.Millisecond)
		}
	}()
	return r
}

// complete проверяет, что от теста дошло всё: номера SDK идут подряд с единицы и
// последнее событие это конец сценария.
func (r *record) complete() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	numbers := map[string][]int{}
	seen := map[string]bool{}
	for _, id := range r.ids {
		if seen[id] {
			return fmt.Errorf("event %s came twice", id)
		}
		seen[id] = true
		prefix, number, ok := strings.Cut(id, "-")
		n, err := strconv.Atoi(number)
		if ok && err == nil && prefix != "file" && prefix != "out" {
			numbers[prefix] = append(numbers[prefix], n)
		}
	}
	if r.repeats > 0 {
		return fmt.Errorf("%d events were repeated after a reconnect", r.repeats)
	}
	if len(numbers) != 1 {
		return fmt.Errorf("events of %d processes, want 1", len(numbers))
	}
	for prefix, list := range numbers {
		if !slices.IsSorted(list) {
			return fmt.Errorf("events of %s are out of order", prefix)
		}
		// Номер занимает и приложенный файл, он приходит под своим id.
		if want := list[len(list)-1] - len(r.files); len(list) != want {
			return fmt.Errorf("%d events of %d arrived", len(list), want)
		}
	}
	return nil
}
