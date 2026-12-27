package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/scheduler/internal/run"
	"go.akarpov.ru/canaryguard/scheduler/internal/schedule"
)

const (
	waitLimit    = 25 * time.Second
	pollInterval = time.Second
	// resolveLimit меньше, чем живёт бронь запуска.
	resolveLimit = 5 * time.Second
	// tokenSlack: агент должен успеть дослать события после долгого обрыва.
	tokenSlack = 24 * time.Hour
)

type Dispatcher struct {
	Runs      *run.Store
	Schedules *schedule.Store
	Scenarios canaryguardv1connect.ScenarioServiceClient
	Signer    *auth.Signer
}

// Acquire ждёт задание для агента. Если его так и не появилось, возвращает nil.
func (d *Dispatcher) Acquire(ctx context.Context, who auth.Principal, agent, pool string) (*v1.Job, error) {
	deadline := time.Now().Add(waitLimit)
	for {
		queued := d.Runs.Queued.Changed()
		if err := d.Runs.SeeAgent(ctx, agent, pool); err != nil {
			return nil, err
		}
		job, err := d.next(ctx, who, agent, pool)
		if job != nil || err != nil {
			return job, err
		}
		if time.Now().After(deadline) {
			return nil, nil
		}
		// Запуск мог поставить другой экземпляр, о нём сигнала не будет.
		if err := wake.Wait(ctx, queued, pollInterval); err != nil {
			return nil, err
		}
	}
}

func (d *Dispatcher) next(ctx context.Context, who auth.Principal, agent, pool string) (*v1.Job, error) {
	for {
		r, ok, err := d.Runs.Claim(ctx, pool, who.Projects)
		if err != nil || !ok {
			return nil, err
		}
		scenario, err := d.resolve(ctx, r)
		if err != nil {
			return nil, err
		}
		if scenario == nil {
			continue
		}
		started, ok, err := d.Runs.Begin(ctx, r, who.ID, agent)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		return d.job(started, scenario.GetSpec())
	}
}

// resolve берёт в control сценарий с секретами. nil без ошибки значит, что
// запуск выполнить нельзя и он уже завершён.
func (d *Dispatcher) resolve(ctx context.Context, r run.Run) (*v1.Scenario, error) {
	callCtx, cancel := context.WithTimeout(ctx, resolveLimit)
	defer cancel()
	resp, err := d.Scenarios.ResolveScenario(callCtx, &v1.ResolveScenarioRequest{Id: r.ScenarioID})
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		if err := d.Schedules.DisableScenario(ctx, r.ScenarioID, "scenario was deleted"); err != nil {
			return nil, err
		}
		return nil, d.Runs.Reject(ctx, r, "scenario was deleted")
	case connect.CodeInvalidArgument:
		return nil, d.Runs.Reject(ctx, r, message(err))
	}
	if err != nil {
		// Запуск ни при чём: вернём его в очередь, а агент придёт позже.
		if err := d.Runs.Release(context.WithoutCancel(ctx), r); err != nil {
			slog.WarnContext(ctx, "release claim", "run", r.ID, "err", err)
		}
		return nil, fmt.Errorf("control does not answer, %v: %w", err, errs.Unavailable)
	}
	return resp.GetScenario(), nil
}

func (d *Dispatcher) job(r run.Run, spec *v1.ScenarioSpec) (*v1.Job, error) {
	token, err := d.Signer.Sign(auth.ForRun(r.ID, r.ProjectID, r.ScenarioID), spec.GetTimeout().AsDuration()+tokenSlack)
	if err != nil {
		return nil, err
	}
	return &v1.Job{
		RunId: r.ID, Image: spec.GetImage(), Command: spec.GetCommand(), Env: spec.GetEnv(), Limits: spec.GetLimits(),
		Timeout: spec.GetTimeout(), SilenceTimeout: spec.GetSilenceTimeout(), TelemetryToken: token,
	}, nil
}

func message(err error) string {
	if e, ok := errors.AsType[*connect.Error](err); ok {
		return e.Message()
	}
	return err.Error()
}
