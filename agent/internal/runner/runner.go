package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.truskovsky.ru/canaryguard/agent/internal/docker"
	"go.truskovsky.ru/canaryguard/agent/internal/relay"
)

const (
	stopGrace    = 10 * time.Second
	cleanupLimit = 30 * time.Second
	outputGrace  = 5 * time.Second

	// Коды выхода, которые дают сигналы SIGKILL и SIGTERM.
	killed, terminated = 128 + 9, 128 + 15
)

type Engine interface {
	Pull(ctx context.Context, image string) error
	Create(ctx context.Context, spec docker.Spec) (string, error)
	Start(ctx context.Context, id string) error
	Output(ctx context.Context, id string, stdout, stderr io.Writer) error
	Wait(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	Inspect(ctx context.Context, id string) (docker.Exit, error)
	Remove(ctx context.Context, id string) error
}

type Runner struct {
	Engine   Engine
	Sessions *relay.Sessions
	Put      func(runID, token string, events []*v1.Event) error
	// RelayURL это адрес, по которому агента видят контейнеры.
	RelayURL string
	// AllowedImages это шаблоны path.Match. Пустой список разрешает любые образы.
	AllowedImages []string
}

// Run выполняет задание и возвращает отчёт о нём. Отмена ctx значит, что агента
// выключают.
func (r *Runner) Run(ctx context.Context, job *v1.Job) *v1.CompleteJobRequest {
	began := time.Now()
	report := func(outcome v1.Outcome, message string) *v1.CompleteJobRequest {
		return &v1.CompleteJobRequest{
			RunId: job.GetRunId(), Outcome: outcome, Message: message,
			StartedAt: timestamppb.New(began), FinishedAt: timestamppb.Now(),
		}
	}
	// notStarted отличает настоящую неудачу от того, что агента начали выключать.
	notStarted := func(outcome v1.Outcome, err error) *v1.CompleteJobRequest {
		if ctx.Err() != nil {
			return report(v1.Outcome_OUTCOME_AGENT_STOPPED, "")
		}
		return report(outcome, err.Error())
	}
	if !r.allowed(job.GetImage()) {
		return report(v1.Outcome_OUTCOME_START_FAILED, fmt.Sprintf("image %s is not allowed on this agent", job.GetImage()))
	}
	if err := r.Engine.Pull(ctx, job.GetImage()); err != nil {
		return notStarted(v1.Outcome_OUTCOME_IMAGE_PULL_FAILED, err)
	}

	session := r.Sessions.Open(job.GetRunId(), job.GetTelemetryToken())
	defer session.Close()
	container, err := r.Engine.Create(ctx, r.spec(job, session))
	if err != nil {
		return notStarted(v1.Outcome_OUTCOME_START_FAILED, err)
	}
	// Дальше ctx могут отменить в любой момент, а прибраться нужно всё равно.
	alive := context.WithoutCancel(ctx)
	defer func() {
		cleanup, cancel := context.WithTimeout(alive, cleanupLimit)
		defer cancel()
		if err := r.Engine.Remove(cleanup, container); err != nil {
			slog.ErrorContext(ctx, "remove container", "run", job.GetRunId(), "container", container, "err", err)
		}
	}()
	if err := r.Engine.Start(ctx, container); err != nil {
		return notStarted(v1.Outcome_OUTCOME_START_FAILED, err)
	}
	began = time.Now()
	session.Touch()
	finishOutput := r.follow(alive, container, job, session)

	outcome, message := r.watch(ctx, container, job, session, began)
	if outcome != v1.Outcome_OUTCOME_EXITED {
		if err := r.Engine.Stop(alive, container, stopGrace); err != nil {
			slog.WarnContext(ctx, "stop container", "run", job.GetRunId(), "err", err)
		}
	}
	finishOutput()

	inspect, cancel := context.WithTimeout(alive, cleanupLimit)
	defer cancel()
	exit, err := r.Engine.Inspect(inspect, container)
	switch {
	case err != nil && outcome == v1.Outcome_OUTCOME_EXITED:
		return report(v1.Outcome_OUTCOME_START_FAILED, fmt.Sprintf("container disappeared: %v", err))
	case exit.OOM && exit.Code != 0 && ctx.Err() == nil:
		// Память могла кончиться не у самого теста, а у браузера под ним. Тогда
		// тест зависает, но настоящая причина эта.
		outcome, message = v1.Outcome_OUTCOME_OOM_KILLED, fmt.Sprintf("out of memory, the limit is %d MB", job.GetLimits().GetMemoryMb())
	case outcome == v1.Outcome_OUTCOME_EXITED && (exit.Code == killed || exit.Code == terminated):
		// Внешняя остановка контейнера не должна снижать доступность сервиса.
		outcome = v1.Outcome_OUTCOME_KILLED
	case outcome == v1.Outcome_OUTCOME_EXITED && exit.Code != 0:
		message = session.Failure()
	}
	out := report(outcome, message)
	out.ExitCode = exit.Code
	return out
}

func (r *Runner) allowed(image string) bool {
	return len(r.AllowedImages) == 0 || slices.ContainsFunc(r.AllowedImages, func(pattern string) bool {
		ok, err := path.Match(pattern, image)
		return err == nil && ok
	})
}

func (r *Runner) spec(job *v1.Job, session *relay.Session) docker.Spec {
	env := maps.Clone(job.GetEnv())
	if env == nil {
		env = map[string]string{}
	}
	env["CANARY_RUN_ID"], env["CANARY_TELEMETRY_URL"], env["CANARY_TOKEN"] = job.GetRunId(), r.RelayURL, session.Token
	list := make([]string, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		list = append(list, k+"="+env[k])
	}
	return docker.Spec{
		RunID: job.GetRunId(), Image: job.GetImage(), Command: job.GetCommand(), Env: list,
		CPUMillis: job.GetLimits().GetCpuMillis(), MemoryMB: job.GetLimits().GetMemoryMb(), Pids: job.GetLimits().GetPids(),
	}
}

// follow пересылает вывод контейнера. Возвращённая функция дожидается остатка:
// вывод кончается вместе с контейнером.
func (r *Runner) follow(ctx context.Context, container string, job *v1.Job, session *relay.Session) (finish func()) {
	ctx, cancel := context.WithCancel(ctx)
	out := &output{touch: session.Touch, put: func(events []*v1.Event) error {
		return r.Put(job.GetRunId(), job.GetTelemetryToken(), events)
	}}
	done := make(chan struct{})
	go out.keepFlushing(ctx)
	go func() {
		defer close(done)
		stdout := &stream{out: out, level: v1.LogLevel_LOG_LEVEL_INFO}
		stderr := &stream{out: out, level: v1.LogLevel_LOG_LEVEL_ERROR}
		if err := r.Engine.Output(ctx, container, stdout, stderr); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "read container output", "run", job.GetRunId(), "err", err)
		}
		stdout.close()
		stderr.close()
	}()
	return func() {
		select {
		case <-done:
		case <-time.After(outputGrace):
		}
		cancel()
		<-done
		out.flush()
	}
}

func (r *Runner) watch(ctx context.Context, container string, job *v1.Job, session *relay.Session, began time.Time) (v1.Outcome, string) {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() { exited <- r.Engine.Wait(waitCtx, container) }()

	timeout, silence := job.GetTimeout().AsDuration(), job.GetSilenceTimeout().AsDuration()
	for {
		left := time.Until(began.Add(timeout))
		quiet := time.Until(session.LastActivity().Add(silence))
		if left <= 0 {
			return v1.Outcome_OUTCOME_TIMEOUT, "ran longer than " + human(timeout)
		}
		if quiet <= 0 {
			return v1.Outcome_OUTCOME_SILENCE, "no activity for " + human(silence)
		}
		select {
		case err := <-exited:
			if err == nil || !errors.Is(err, context.Canceled) {
				return v1.Outcome_OUTCOME_EXITED, ""
			}
			return v1.Outcome_OUTCOME_AGENT_STOPPED, ""
		case <-ctx.Done():
			return v1.Outcome_OUTCOME_AGENT_STOPPED, ""
		case <-time.After(min(left, quiet)):
		}
	}
}

func human(d time.Duration) string {
	if d >= 2*time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%g s", d.Seconds())
}
