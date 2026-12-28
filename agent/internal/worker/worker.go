// Package worker берёт у платформы задания и держит их аренду.
package worker

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.truskovsky.ru/canaryguard/agent/internal/docker"
)

const (
	// Платформа держит запрос до 25 секунд.
	acquireLimit = 40 * time.Second
	renewEvery   = 15 * time.Second
	renewLimit   = 10 * time.Second
)

type Workers struct {
	Agents      canaryguardv1connect.AgentServiceClient
	Run         func(context.Context, *v1.Job) *v1.CompleteJobRequest
	Done        func(*v1.CompleteJobRequest) error
	Agent, Pool string
	Slots       int
	RenewEvery  time.Duration // в тестах меньше
}

// Work выполняет задания, пока не отменят ctx, и возвращается, когда все
// контейнеры остановлены.
func (w *Workers) Work(ctx context.Context) {
	var wg sync.WaitGroup
	for range w.Slots {
		wg.Go(func() { w.loop(ctx) })
	}
	wg.Wait()
}

func (w *Workers) loop(ctx context.Context) {
	pause := backoff.Backoff{Min: time.Second, Max: 30 * time.Second}
	for ctx.Err() == nil {
		asked := time.Now()
		callCtx, cancel := context.WithTimeout(ctx, acquireLimit)
		resp, err := w.Agents.AcquireJob(callCtx, &v1.AcquireJobRequest{Agent: w.Agent, Pool: w.Pool})
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "cannot get a job", "err", err)
			}
			_ = pause.Wait(ctx)
			continue
		}
		pause.Reset()
		if resp.GetJob() == nil {
			// При мгновенном пустом ответе ограничиваем частоту опроса.
			_ = backoff.Sleep(ctx, time.Until(asked.Add(time.Second)))
			continue
		}
		w.execute(ctx, resp.GetJob())
	}
}

func (w *Workers) execute(ctx context.Context, job *v1.Job) {
	log := slog.With("run", job.GetRunId(), "image", job.GetImage())
	log.InfoContext(ctx, "run started")
	// Аренду продлеваем, даже когда агента выключают: контейнеру ещё дают
	// завершиться.
	renewing, stop := context.WithCancel(context.WithoutCancel(ctx))
	var wg sync.WaitGroup
	wg.Go(func() { w.renew(renewing, job.GetRunId()) })
	result := w.Run(ctx, job)
	if err := w.Done(result); err != nil {
		log.ErrorContext(ctx, "result is lost, the platform will mark the run as lost", "err", err)
	}
	stop()
	wg.Wait()
	log.InfoContext(ctx, "run finished", "outcome", result.GetOutcome().String(), "exit_code", result.GetExitCode(), "message", result.GetMessage())
}

// renew продлевает аренду. Неудача ничего не меняет: запуск идёт дальше, а его
// итог платформа примет и после того, как сочтёт запуск потерянным.
func (w *Workers) renew(ctx context.Context, runID string) {
	every := w.RenewEvery
	if every == 0 {
		every = renewEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, renewLimit)
		if _, err := w.Agents.RenewJob(callCtx, &v1.RenewJobRequest{RunId: runID}); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "cannot renew the lease, the run goes on", "run", runID, "err", err)
		}
		cancel()
	}
}

type Leftovers interface {
	Leftovers(context.Context) ([]docker.Leftover, error)
	Remove(ctx context.Context, id string) error
}

// Clean удаляет контейнеры, оставшиеся от прошлого процесса агента, и сообщает
// об их запусках: токены этих тестов уже не действуют, продолжать их незачем.
func Clean(ctx context.Context, engine Leftovers, done func(*v1.CompleteJobRequest) error) error {
	left, err := engine.Leftovers(ctx)
	if err != nil {
		return err
	}
	for _, c := range left {
		slog.WarnContext(ctx, "removing a container of the previous agent process", "run", c.RunID)
		if err := engine.Remove(ctx, c.ID); err != nil {
			return err
		}
		if err := done(&v1.CompleteJobRequest{
			RunId: c.RunID, Outcome: v1.Outcome_OUTCOME_AGENT_STOPPED, Message: "agent was restarted",
			StartedAt: timestamppb.New(c.CreatedAt), FinishedAt: timestamppb.Now(),
		}); err != nil {
			return err
		}
	}
	return nil
}
