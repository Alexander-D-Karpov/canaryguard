package e2e

import (
	"context"
	"errors"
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
	mu    sync.Mutex
	after int64
	trace
}

type trace struct {
	ids       []string
	results   []*v1.Run
	files     int
	passed    int
	failed    int
	lines     int
	ends      int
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
	case e.GetScenarioComplete() != nil:
		r.ends++
	case e.GetStepPass() != nil:
		r.passed++
	case e.GetStepFail() != nil:
		r.failed++
	case e.GetLogChunk() != nil:
		r.lines++
	case e.GetFileAttached() != nil:
		r.files++
	}
}

func (r *record) snapshot() trace {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.trace
	t.ids = slices.Clone(t.ids)
	t.results = slices.Clone(t.results)
	return t
}

func (r trace) final() *v1.Run {
	if len(r.results) == 0 {
		return nil
	}
	return r.results[len(r.results)-1]
}

func (r trace) statuses() (out []v1.RunStatus) {
	for _, run := range r.results {
		out = append(out, run.GetStatus())
	}
	return out
}

// follow читает поток в фоне и после обрыва подключается снова, как страница.
// Если dropEvery больше нуля, рвёт связь сам после стольких сообщений.
func follow(ctx context.Context, c *stand.Client, run string, dropEvery int) *record {
	r := &record{}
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

// Итог, файл и события идут через независимые очереди. После обрыва связи
// итог и чек могут прийти раньше последней пачки событий SDK.
func (r trace) checkoutReady() bool {
	return r.final().GetStatus() == passed && r.files > 0 && r.ends > 0
}

func (r trace) checkCheckout() error {
	return errors.Join(
		r.complete(),
		expect(r.final().GetStatus() == passed, "result %v, want PASSED", r.final().GetStatus()),
		expect(r.files == 1, "%d files, want 1", r.files),
		expect(r.ends == 1, "%d scenario completions, want 1", r.ends),
		expect(r.passed == 7 && r.failed == 0, "%d passed, %d failed steps, want 7 passed", r.passed, r.failed),
	)
}

// Номера SDK идут подряд с единицы. Позиции в общем журнале могут иметь пропуски.
func (r trace) complete() error {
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
		if want := list[len(list)-1] - r.files; len(list) != want {
			return fmt.Errorf("%d events of %d arrived", len(list), want)
		}
	}
	return nil
}
