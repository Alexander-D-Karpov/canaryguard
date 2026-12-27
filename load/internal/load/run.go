package load

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/rpc"
)

const (
	probeRate = 10 // запросов управления в секунду
	readers   = 8
)

type Config struct {
	HTTP     *http.Client
	URL      string
	Key      string // ключ с projects:read и runs:read
	Canaries []Canary
	Rate     float64 // событий в секунду на всех
	Duration time.Duration
	Baseline time.Duration // замер управления без нагрузки
	Quiet    time.Duration // сколько ждать отставшие события
	Seed     uint64
	Note     string // железо и всё, что стоит знать читателю отчёта
}

type Report struct {
	Config    Config
	Began     time.Time
	Took      time.Duration
	Accepted  int
	Stored    Stored
	Ingest    Latency
	Errors    int
	Busy      int
	Baseline  Latency
	Control   Latency
	Refused   int // отказов управления
	CaughtUp  time.Duration
	PerMinute []Minute
}

type Minute struct{ Ingest, Control Latency }

// Rate это принятые события в секунду.
func (r Report) Rate() float64 { return float64(r.Accepted) / r.Took.Seconds() }

func Run(ctx context.Context, cfg Config, progress func(string)) (Report, error) {
	r := Report{Config: cfg}
	projects := canaryguardv1connect.NewProjectServiceClient(rpc.External(cfg.HTTP, cfg.URL, cfg.Key))
	if _, err := projects.ListProjects(ctx, &v1.ListProjectsRequest{}); err != nil {
		return r, fmt.Errorf("list projects: %w", err)
	}
	progress(fmt.Sprintf("control without load, %v", cfg.Baseline))
	idle := &samples{began: time.Now()}
	probe(ctx, projects, idle, time.Now().Add(cfg.Baseline))
	r.Baseline = idle.total()

	progress(fmt.Sprintf("%d canaries, %g events per second, %v", len(cfg.Canaries), cfg.Rate, cfg.Duration))
	r.Began = time.Now()
	end := r.Began.Add(cfg.Duration)
	ingest, control := &samples{began: r.Began}, &samples{began: r.Began}
	var busy atomic.Int64
	canaries := make([]*canary, len(cfg.Canaries))
	g, gctx := errgroup.WithContext(ctx)
	for i, c := range cfg.Canaries {
		canaries[i] = newCanary(cfg.HTTP, cfg.URL, c, cfg.Rate/float64(len(cfg.Canaries)), rand.New(rand.NewPCG(cfg.Seed, uint64(i))), ingest, &busy)
		g.Go(func() error { return canaries[i].run(gctx, r.Began, end) })
	}
	g.Go(func() error { probe(gctx, projects, control, end); return nil })
	if err := g.Wait(); err != nil {
		return r, err
	}
	r.Took = time.Since(r.Began)
	r.Ingest, r.Errors, r.Busy = ingest.total(), ingest.failed, int(busy.Load())
	r.Control, r.Refused = control.total(), control.failed
	for i := range int(cfg.Duration.Minutes() + 0.999) {
		r.PerMinute = append(r.PerMinute, Minute{ingest.minute(i), control.minute(i)})
	}

	progress("checking that every accepted event is stored")
	stopped := time.Now()
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(readers)
	var mu sync.Mutex
	for i, c := range canaries {
		r.Accepted += c.sent
		g.Go(func() error {
			stored, err := verify(gctx, cfg, cfg.Canaries[i].RunID, c.sent, cfg.Quiet)
			mu.Lock()
			defer mu.Unlock()
			r.Stored.add(stored)
			return err
		})
	}
	err := g.Wait()
	r.CaughtUp = time.Since(stopped)
	return r, err
}

// probe спрашивает список проектов десять раз в секунду, не дожидаясь прошлых
// ответов.
func probe(ctx context.Context, projects canaryguardv1connect.ProjectServiceClient, to *samples, end time.Time) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for at := time.Now(); at.Before(end); at = at.Add(time.Second / probeRate) {
		if backoff.Sleep(ctx, time.Until(at)) != nil {
			return
		}
		wg.Go(func() {
			callCtx, cancel := context.WithTimeout(ctx, callLimit)
			defer cancel()
			asked := time.Now()
			if _, err := projects.ListProjects(callCtx, &v1.ListProjectsRequest{}); err != nil {
				to.fail()
				return
			}
			to.add(time.Since(asked))
		})
	}
}
