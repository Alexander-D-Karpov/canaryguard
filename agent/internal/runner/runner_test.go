package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.truskovsky.ru/canaryguard/agent/internal/docker"
	"go.truskovsky.ru/canaryguard/agent/internal/relay"
)

type fakeDocker struct {
	pullErr, startErr error
	test              func(ctx context.Context, spec docker.Spec, stdout, stderr io.Writer) docker.Exit

	mu      sync.Mutex
	calls   []string
	spec    docker.Spec
	cancel  context.CancelFunc
	started chan struct{}
	done    chan struct{}
	exit    docker.Exit
}

func (d *fakeDocker) note(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, s)
}

func (d *fakeDocker) Pull(context.Context, string) error { d.note("pull"); return d.pullErr }

func (d *fakeDocker) Create(_ context.Context, s docker.Spec) (string, error) {
	d.note("create")
	d.spec, d.started, d.done = s, make(chan struct{}), make(chan struct{})
	return "c1", nil
}
func (d *fakeDocker) Start(context.Context, string) error { d.note("start"); return d.startErr }

func (d *fakeDocker) Output(_ context.Context, _ string, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.cancel = cancel
	close(d.started)
	d.exit = d.test(ctx, d.spec, stdout, stderr)
	close(d.done)
	return nil
}

func (d *fakeDocker) Wait(ctx context.Context, _ string) error {
	select {
	case <-d.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *fakeDocker) Stop(context.Context, string, time.Duration) error {
	d.note("stop")
	<-d.started
	d.cancel()
	<-d.done
	return nil
}
func (d *fakeDocker) Inspect(context.Context, string) (docker.Exit, error) { return d.exit, nil }
func (d *fakeDocker) Remove(ctx context.Context, _ string) error {
	d.note("remove")
	return ctx.Err()
}

func job() *v1.Job {
	return &v1.Job{
		RunId: "run", Image: "canaryguard/canary-http:local", TelemetryToken: "platform-token",
		Env: map[string]string{"TARGET": "http://shop", "CANARY_TOKEN": "forged"}, Limits: &v1.Limits{CpuMillis: 500, MemoryMb: 64, Pids: 50},
		Timeout: durationpb.New(2 * time.Minute), SilenceTimeout: durationpb.New(30 * time.Second),
	}
}

type outcome struct {
	*v1.CompleteJobRequest
	logs []string
}

func execute(ctx context.Context, d *fakeDocker, change func(*Runner)) outcome {
	var mu sync.Mutex
	var out outcome
	r := &Runner{Engine: d, Sessions: relay.NewSessions(), RelayURL: "http://agent:4000", Put: func(run, token string, events []*v1.Event) error {
		mu.Lock()
		defer mu.Unlock()
		if run != "run" || token != "platform-token" {
			return errors.New("wrong run")
		}
		for _, e := range events {
			out.logs = append(out.logs, fmt.Sprintf("%s %s %s", e.GetId(), e.GetLogChunk().GetLevel(), e.GetLogChunk().GetText()))
		}
		return nil
	}}
	if change != nil {
		change(r)
	}
	out.CompleteJobRequest = r.Run(ctx, job())
	return out
}

func TestOutcomes(t *testing.T) {
	type test = func(context.Context, docker.Spec, io.Writer, io.Writer) docker.Exit
	exit := func(code int32, oom bool) test {
		return func(_ context.Context, _ docker.Spec, stdout, stderr io.Writer) docker.Exit {
			time.Sleep(3 * time.Second)
			_, _ = io.WriteString(stdout, "one\ntw")
			_, _ = io.WriteString(stderr, "\x1b[31mbad\x1b[0m\r\n")
			_, _ = io.WriteString(stdout, "o\nno newline")
			return docker.Exit{Code: code, OOM: oom}
		}
	}
	hang := func(noise time.Duration, code int32, oom bool) test {
		return func(ctx context.Context, _ docker.Spec, stdout, _ io.Writer) docker.Exit {
			for {
				var tick <-chan time.Time
				if noise > 0 {
					tick = time.After(noise)
				}
				select {
				case <-tick:
					_, _ = io.WriteString(stdout, "alive\n")
				case <-ctx.Done():
					return docker.Exit{Code: code, OOM: oom}
				}
			}
		}
	}
	for name, tc := range map[string]struct {
		docker  *fakeDocker
		change  func(*Runner)
		want    v1.Outcome
		code    int32
		message string
		took    time.Duration
		calls   string
	}{
		"passed":        {docker: &fakeDocker{test: exit(0, false)}, want: v1.Outcome_OUTCOME_EXITED, took: 3 * time.Second, calls: "pull create start remove"},
		"failed":        {docker: &fakeDocker{test: exit(3, false)}, want: v1.Outcome_OUTCOME_EXITED, code: 3, took: 3 * time.Second, calls: "pull create start remove"},
		"killed":        {docker: &fakeDocker{test: exit(137, false)}, want: v1.Outcome_OUTCOME_KILLED, code: 137, took: 3 * time.Second, calls: "pull create start remove"},
		"out of memory": {docker: &fakeDocker{test: exit(137, true)}, want: v1.Outcome_OUTCOME_OOM_KILLED, code: 137, message: "out of memory, the limit is 64 MB", took: 3 * time.Second, calls: "pull create start remove"},
		"timeout":       {docker: &fakeDocker{test: hang(20*time.Second, 143, false)}, want: v1.Outcome_OUTCOME_TIMEOUT, code: 143, message: "ran longer than 2 min", took: 2 * time.Minute, calls: "pull create start stop remove"},
		"silence":       {docker: &fakeDocker{test: hang(0, 143, false)}, want: v1.Outcome_OUTCOME_SILENCE, code: 143, message: "no activity for 30 s", took: 30 * time.Second, calls: "pull create start stop remove"},
		"browser ran out of memory": {docker: &fakeDocker{test: hang(0, 143, true)}, want: v1.Outcome_OUTCOME_OOM_KILLED, code: 143,
			message: "out of memory, the limit is 64 MB", took: 30 * time.Second, calls: "pull create start stop remove"},
		"no image":  {docker: &fakeDocker{pullErr: errors.New("no such image")}, want: v1.Outcome_OUTCOME_IMAGE_PULL_FAILED, message: "no such image", calls: "pull"},
		"bad entry": {docker: &fakeDocker{startErr: errors.New("exec: not found")}, want: v1.Outcome_OUTCOME_START_FAILED, message: "exec: not found", calls: "pull create start remove"},
		"not allowed": {docker: &fakeDocker{}, change: func(r *Runner) { r.AllowedImages = []string{"shop/*", "canaryguard/*/x"} }, want: v1.Outcome_OUTCOME_START_FAILED,
			message: "image canaryguard/canary-http:local is not allowed on this agent"},
		"allowed": {docker: &fakeDocker{test: exit(0, false)}, change: func(r *Runner) { r.AllowedImages = []string{"shop/*", "canaryguard/*"} },
			want: v1.Outcome_OUTCOME_EXITED, took: 3 * time.Second, calls: "pull create start remove"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := execute(t.Context(), tc.docker, tc.change)
				if got.GetOutcome() != tc.want || got.GetExitCode() != tc.code || got.GetMessage() != tc.message {
					t.Errorf("got %v", got.CompleteJobRequest)
				}
				if took := got.GetFinishedAt().AsTime().Sub(got.GetStartedAt().AsTime()); took != tc.took {
					t.Errorf("took %v, want %v", took, tc.took)
				}
				if calls := strings.Join(tc.docker.calls, " "); calls != tc.calls {
					t.Errorf("calls %q, want %q", calls, tc.calls)
				}
				if name == "passed" {
					want := []string{"out-1 LOG_LEVEL_INFO one", "out-2 LOG_LEVEL_ERROR bad", "out-3 LOG_LEVEL_INFO two", "out-4 LOG_LEVEL_INFO no newline"}
					if !slices.Equal(got.logs, want) {
						t.Errorf("logs %q", got.logs)
					}
				}
			})
		})
	}
}

func TestStoppedAgentStopsTheTest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &fakeDocker{test: func(ctx context.Context, _ docker.Spec, _, _ io.Writer) docker.Exit {
			<-ctx.Done()
			return docker.Exit{Code: 143}
		}}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(5*time.Second, cancel)
		got := execute(ctx, d, nil)
		if got.GetOutcome() != v1.Outcome_OUTCOME_AGENT_STOPPED || !slices.Contains(d.calls, "stop") || !slices.Contains(d.calls, "remove") {
			t.Fatalf("%v, calls %v", got.CompleteJobRequest, d.calls)
		}
	})
}

func TestTestGetsOnlyLocalToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var env []string
		d := &fakeDocker{test: func(_ context.Context, s docker.Spec, _, _ io.Writer) docker.Exit {
			env = s.Env
			return docker.Exit{}
		}}
		execute(t.Context(), d, nil)
		all := strings.Join(env, "\n")
		if strings.Contains(all, "platform-token") || strings.Contains(all, "forged") || !strings.Contains(all, "CANARY_TOKEN=cg_") ||
			!strings.Contains(all, "CANARY_RUN_ID=run") || !strings.Contains(all, "CANARY_TELEMETRY_URL=http://agent:4000") || !strings.Contains(all, "TARGET=http://shop") {
			t.Fatalf("env:\n%s", all)
		}
	})
}

func TestEndlessOutputIsCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &fakeDocker{test: func(_ context.Context, _ docker.Spec, stdout, _ io.Writer) docker.Exit {
			chunk := []byte(strings.Repeat("y", 40<<10) + "\n")
			for range 600 { // 24 МБ
				_, _ = stdout.Write(chunk)
			}
			return docker.Exit{}
		}}
		got := execute(t.Context(), d, nil)
		size := 0
		for _, l := range got.logs {
			size += len(l)
		}
		last := got.logs[len(got.logs)-1]
		if size > 11<<20 || size < 9<<20 || !strings.Contains(last, "the rest is not kept") {
			t.Fatalf("kept %d bytes, last %.80q", size, last)
		}
	})
}

func TestHuman(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Minute: "60 s", 2 * time.Minute: "2 min", 90 * time.Second: "90 s", 5 * time.Second: "5 s", 1500 * time.Millisecond: "1.5 s"} {
		if got := human(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
