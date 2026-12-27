package delivery

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/notifier/internal/channel"
	"go.akarpov.ru/canaryguard/notifier/internal/send"
)

const (
	pollInterval = time.Second
	nameLimit    = 3 * time.Second
	maxWait      = time.Hour
)

// Pauses это паузы после каждой неудачной попытки. Попыток на одну больше.
var Pauses = []time.Duration{10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}

type Worker struct {
	Store     *Store
	Channels  *channel.Store
	Scenarios canaryguardv1connect.ScenarioServiceClient
	Send      func(context.Context, channel.Target, send.Message) (string, error)
	Created   *wake.Signal
	Pauses    []time.Duration
	Parallel  int

	mu   sync.Mutex
	busy []string
}

// Run отправляет, пока не отменят ctx. В один канал уходит одно сообщение за
// раз, поэтому медленный получатель задерживает только себя.
func (w *Worker) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for range w.Parallel {
		wg.Go(func() { w.loop(ctx) })
	}
	wg.Wait()
	return ctx.Err()
}

func (w *Worker) loop(ctx context.Context) {
	for ctx.Err() == nil {
		created := w.Created.Changed()
		d, ok, err := w.claim(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "deliveries", "err", err)
			}
			_ = backoff.Sleep(ctx, pollInterval)
			continue
		}
		if !ok {
			_ = wake.Wait(ctx, created, pollInterval)
			continue
		}
		result := w.attempt(ctx, &d)
		// Попытка уже состоялась, поэтому запишем её, даже если нас выключают.
		saving, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if err := w.Store.Save(saving, d, result); err != nil {
			slog.ErrorContext(ctx, "deliveries", "delivery", d.ID, "err", err)
		}
		cancel()
		w.release(d.ChannelID)
		w.Created.Notify() // следующая в этот же канал могла ждать нас
	}
}

func (w *Worker) claim(ctx context.Context) (Delivery, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	d, ok, err := w.Store.Claim(ctx, w.busy)
	if ok {
		w.busy = append(w.busy, d.ChannelID)
	}
	return d, ok, err
}

func (w *Worker) release(channelID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.busy = slices.DeleteFunc(w.busy, func(c string) bool { return c == channelID })
}

func (w *Worker) attempt(ctx context.Context, d *Delivery) Result {
	c, err := w.Channels.Get(ctx, d.ChannelID)
	switch {
	case errors.Is(err, errs.NotFound):
		return Result{Status: "FAILED", LastError: "channel was deleted"}
	case err != nil:
		return w.failed(ctx, d, &send.Error{Detail: "channel cannot be read"})
	case !c.Enabled:
		return Result{Status: "FAILED", LastError: "channel is turned off"}
	}
	name := w.name(ctx, d)
	_, err = w.Send(ctx, c.Target, send.Message{
		ID: d.ID, Kind: send.Kind(d.Kind), CreatedAt: d.CreatedAt, ProjectID: d.ProjectID, ScenarioID: d.ScenarioID, Scenario: name,
		RunID: d.RunID, Status: d.Details.Status, Reason: d.Details.Reason, StartedAt: d.Details.StartedAt, FinishedAt: d.Details.FinishedAt,
		InARow: d.Details.InARow, Since: d.Details.Since,
	})
	if err == nil {
		return Result{Status: "SENT"}
	}
	return w.failed(ctx, d, err)
}

func (w *Worker) failed(ctx context.Context, d *Delivery, err error) Result {
	refusal, ok := errors.AsType[*send.Error](err)
	if !ok {
		refusal = &send.Error{Detail: "internal error"}
	}
	slog.WarnContext(ctx, "alert is not delivered", "delivery", d.ID, "channel", d.ChannelID, "attempt", d.Attempts, "err", refusal.Detail)
	if refusal.Final || int(d.Attempts) > len(w.Pauses) {
		return Result{Status: "FAILED", LastError: refusal.Detail}
	}
	pause := w.Pauses[d.Attempts-1]
	pause += rand.N(pause/5 + 1)
	return Result{Status: "PENDING", LastError: refusal.Detail, RetryIn: min(max(pause, refusal.RetryAfter), maxWait)}
}

// name узнаёт имя сценария. control может не отвечать, но тревога без имени
// лучше, чем никакой.
func (w *Worker) name(ctx context.Context, d *Delivery) string {
	if d.Scenario != "" {
		return d.Scenario
	}
	ctx, cancel := context.WithTimeout(ctx, nameLimit)
	defer cancel()
	resp, err := w.Scenarios.GetScenario(ctx, &v1.GetScenarioRequest{Id: d.ScenarioID})
	switch {
	case err == nil:
		d.Scenario = resp.GetScenario().GetName()
	case connect.CodeOf(err) == connect.CodeNotFound:
		d.Scenario = "Deleted scenario"
	default:
		slog.WarnContext(ctx, "scenario name is not known", "scenario", d.ScenarioID, "err", err)
		return "Scenario " + d.ScenarioID
	}
	return d.Scenario
}
