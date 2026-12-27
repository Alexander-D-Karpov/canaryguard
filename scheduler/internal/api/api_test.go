package api_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg/pgtest"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.akarpov.ru/canaryguard/scheduler/internal/api"
	"go.akarpov.ru/canaryguard/scheduler/internal/dispatch"
	"go.akarpov.ru/canaryguard/scheduler/internal/run"
	"go.akarpov.ru/canaryguard/scheduler/internal/schedule"
	"go.akarpov.ru/canaryguard/scheduler/migrations"
)

type control struct {
	canaryguardv1connect.ScenarioServiceClient

	mu       sync.Mutex
	projects map[string]string // сценарий и его проект
	resolved []string
	fail     error
	delay    time.Duration
}

func (c *control) GetScenario(_ context.Context, req *v1.GetScenarioRequest) (*v1.GetScenarioResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	project, ok := c.projects[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "scenario")
	}
	return &v1.GetScenarioResponse{Scenario: &v1.Scenario{Id: req.GetId(), ProjectId: project}}, nil
}

func (c *control) ResolveScenario(ctx context.Context, req *v1.ResolveScenarioRequest) (*v1.ResolveScenarioResponse, error) {
	c.mu.Lock()
	c.resolved = append(c.resolved, req.GetId())
	project, ok := c.projects[req.GetId()]
	fail, delay := c.fail, c.delay
	c.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail != nil {
		return nil, fail
	}
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "scenario")
	}
	return &v1.ResolveScenarioResponse{Scenario: &v1.Scenario{Id: req.GetId(), ProjectId: project, Spec: &v1.ScenarioSpec{
		Image: "alpine", Env: map[string]string{"PASSWORD": "opened"}, Timeout: durationpb.New(time.Minute), SilenceTimeout: durationpb.New(time.Minute),
	}}}, nil
}

func (c *control) set(change func(*control)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

type fixture struct {
	*rpctest.Server
	db        *pgxpool.Pool
	control   *control
	runs      *run.Store
	schedules *schedule.Store
}

func start(t *testing.T) *fixture {
	t.Helper()
	db := pgtest.New(t, migrations.FS)
	f := &fixture{db: db, control: &control{projects: map[string]string{}}, runs: run.NewStore(db)}
	f.schedules = schedule.NewStore(db, f.runs)
	d := &dispatch.Dispatcher{Runs: f.runs, Schedules: f.schedules, Scenarios: f.control}
	f.Server = rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterScheduleServiceHandler(s, &api.Schedules{Store: f.schedules, Scenarios: f.control})
		canaryguardv1connect.RegisterRunServiceHandler(s, &api.Runs{Store: f.runs, Scenarios: f.control})
		canaryguardv1connect.RegisterAgentServiceHandler(s, &api.Agents{Store: f.runs, Dispatcher: d})
	})
	d.Signer = f.Signer
	return f
}

func (f *fixture) scenario(project string) string {
	s := id.New()
	f.control.set(func(c *control) { c.projects[s] = project })
	return s
}

func (f *fixture) schedule(t *testing.T, scenario, pool string) string {
	t.Helper()
	resp, err := canaryguardv1connect.NewScheduleServiceClient(f.As(rpctest.User)).
		CreateSchedule(t.Context(), &v1.CreateScheduleRequest{ScenarioId: scenario, Cron: "* * * * *", Pool: pool})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetSchedule().GetId()
}

func (f *fixture) due(t *testing.T, scheduleID string, ago time.Duration) {
	t.Helper()
	if _, err := f.db.Exec(t.Context(), "UPDATE schedules SET next_run_at = date_trunc('minute', now() - $2::interval) WHERE id = $1", scheduleID, ago); err != nil {
		t.Fatal(err)
	}
	if err := f.schedules.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) start(t *testing.T, scenario, pool string) string {
	t.Helper()
	resp, err := canaryguardv1connect.NewRunServiceClient(f.As(rpctest.User)).
		StartRun(t.Context(), &v1.StartRunRequest{ScenarioId: scenario, Pool: pool})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetRun().GetId()
}

func (f *fixture) get(t *testing.T, runID string) *v1.Run {
	t.Helper()
	resp, err := canaryguardv1connect.NewRunServiceClient(f.As(rpctest.User)).GetRun(t.Context(), &v1.GetRunRequest{Id: runID})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetRun()
}

func (f *fixture) history(t *testing.T, scheduleID string) []string {
	t.Helper()
	rows, err := f.db.Query(t.Context(), "SELECT rtrim(status || ' ' || reason) FROM runs WHERE schedule_id = $1 ORDER BY id", scheduleID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func agentKey(name string, projects, pools []string) auth.Principal {
	k := rpctest.Key(name, projects, auth.JobsExecute)
	k.Pools = pools
	return k
}

func (f *fixture) agent(p auth.Principal) canaryguardv1connect.AgentServiceClient {
	return canaryguardv1connect.NewAgentServiceClient(f.As(p))
}

func acquire(t *testing.T, c canaryguardv1connect.AgentServiceClient, pool string, limit time.Duration) (*v1.Job, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	resp, err := c.AcquireJob(ctx, &v1.AcquireJobRequest{Agent: "laptop", Pool: pool})
	if connect.CodeOf(err) == connect.CodeDeadlineExceeded {
		return nil, nil
	}
	return resp.GetJob(), err
}

func complete(t *testing.T, c canaryguardv1connect.AgentServiceClient, runID string, outcome v1.Outcome, code int32) error {
	t.Helper()
	_, err := c.CompleteJob(t.Context(), &v1.CompleteJobRequest{
		RunId: runID, Outcome: outcome, ExitCode: code, StartedAt: timestamppb.Now(), FinishedAt: timestamppb.Now(),
	})
	return err
}

func TestScheduledRunGoesAllTheWay(t *testing.T) {
	f := start(t)
	p := id.New()
	sch := f.schedule(t, f.scenario(p), "cloud")
	f.due(t, sch, 0)
	agent := f.agent(agentKey("k1", nil, nil))
	job, err := acquire(t, agent, "cloud", 5*time.Second)
	if err != nil || job == nil {
		t.Fatalf("%v, %v", job, err)
	}
	if job.GetImage() != "alpine" || job.GetEnv()["PASSWORD"] != "opened" {
		t.Fatalf("job %v", job)
	}
	who, err := f.Auth.Tokens.Verify(job.GetTelemetryToken())
	if err != nil || who.RunID != job.GetRunId() || who.Projects[0] != p || who.Kind != auth.Run {
		t.Fatalf("token %+v, %v", who, err)
	}
	if r := f.get(t, job.GetRunId()); r.GetStatus() != v1.RunStatus_RUN_STATUS_RUNNING || r.GetAgent() != "laptop" || r.GetScheduleId() != sch {
		t.Fatalf("run %v", r)
	}
	if _, err := agent.RenewJob(t.Context(), &v1.RenewJobRequest{RunId: job.GetRunId()}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // повтор отчёта безопасен
		if err := complete(t, agent, job.GetRunId(), v1.Outcome_OUTCOME_EXITED, 0); err != nil {
			t.Fatal(err)
		}
	}
	r := f.get(t, job.GetRunId())
	if r.GetStatus() != v1.RunStatus_RUN_STATUS_PASSED || r.GetRevision() != 3 || r.GetExitCode() != 0 || r.GetFinishedAt() == nil {
		t.Fatalf("run %v", r)
	}
	rpctest.WantCode(t, complete(t, agent, job.GetRunId(), v1.Outcome_OUTCOME_EXITED, 1), connect.CodeAlreadyExists)
}

func TestTwoInstancesFireOnce(t *testing.T) {
	f := start(t)
	sch := f.schedule(t, f.scenario(id.New()), "cloud")
	if _, err := f.db.Exec(t.Context(), "UPDATE schedules SET next_run_at = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		other := schedule.NewStore(f.db, run.NewStore(f.db))
		wg.Go(func() {
			if err := other.Tick(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if h := f.history(t, sch); len(h) != 1 {
		t.Fatalf("runs %q", h)
	}
}

func TestEachRunIsGivenOnce(t *testing.T) {
	f := start(t)
	scenario := f.scenario(id.New())
	const runs, agents = 10, 20
	for range runs {
		f.start(t, scenario, "cloud")
	}
	agent := f.agent(agentKey("k1", nil, nil))
	var wg sync.WaitGroup
	var mu sync.Mutex
	given := map[string]int{}
	for range agents {
		wg.Go(func() {
			job, err := acquire(t, agent, "cloud", 1500*time.Millisecond)
			if err != nil {
				t.Error(err)
			}
			if job != nil {
				mu.Lock()
				given[job.GetRunId()]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(given) != runs {
		t.Fatalf("given %d runs, want %d", len(given), runs)
	}
	for r, n := range given {
		if n != 1 {
			t.Errorf("run %s was given %d times", r, n)
		}
	}
}

func TestKeySeesOnlyItsProjectsAndPools(t *testing.T) {
	f := start(t)
	a, b := id.New(), id.New()
	scenarioB := f.scenario(b)
	runB := f.start(t, scenarioB, "fog") // старше
	runA := f.start(t, f.scenario(a), "fog")
	agent := f.agent(agentKey("ka", []string{a}, []string{"fog"}))
	job, err := acquire(t, agent, "fog", 5*time.Second)
	if err != nil || job.GetRunId() != runA {
		t.Fatalf("got %v, %v, want run of project A", job, err)
	}
	if job, _ := acquire(t, agent, "fog", 1200*time.Millisecond); job != nil {
		t.Fatalf("got run of another project: %v", job)
	}
	if s := f.get(t, runB).GetStatus(); s != v1.RunStatus_RUN_STATUS_QUEUED {
		t.Fatalf("run B is %v", s)
	}
	if slices.Contains(f.control.resolved, scenarioB) {
		t.Fatal("secrets of project B were opened")
	}
	_, err = acquire(t, agent, "cloud", time.Second)
	rpctest.WantCode(t, err, connect.CodePermissionDenied)

	_, err = f.agent(rpctest.User).AcquireJob(t.Context(), &v1.AcquireJobRequest{Agent: "x", Pool: "fog"})
	rpctest.WantCode(t, err, connect.CodePermissionDenied)

	stranger := f.agent(agentKey("kb", nil, nil))
	_, err = stranger.RenewJob(t.Context(), &v1.RenewJobRequest{RunId: runA})
	rpctest.WantCode(t, err, connect.CodePermissionDenied)
	rpctest.WantCode(t, complete(t, stranger, runA, v1.Outcome_OUTCOME_EXITED, 0), connect.CodePermissionDenied)
}

func TestControlIsDown(t *testing.T) {
	f := start(t)
	r := f.start(t, f.scenario(id.New()), "cloud")
	f.control.set(func(c *control) { c.fail = connect.NewError(connect.CodeUnavailable, "down") })
	agent := f.agent(agentKey("k1", nil, nil))
	_, err := acquire(t, agent, "cloud", 5*time.Second)
	rpctest.WantCode(t, err, connect.CodeUnavailable)
	if err := f.runs.Expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s := f.get(t, r).GetStatus(); s != v1.RunStatus_RUN_STATUS_QUEUED {
		t.Fatalf("run is %v while control is down", s)
	}
	f.control.set(func(c *control) { c.fail = nil })
	if job, err := acquire(t, agent, "cloud", 5*time.Second); err != nil || job.GetRunId() != r {
		t.Fatalf("%v, %v", job, err)
	}
}

// Пока один агент ждёт control, запуск забронирован. Истекла бронь: его берёт
// другой, а опоздавший ответ первого уже ничего не меняет.
func TestStaleClaimCannotStart(t *testing.T) {
	f := start(t)
	runID := f.start(t, f.scenario(id.New()), "cloud")
	first, ok, err := f.runs.Claim(t.Context(), "cloud", nil)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, _ := f.runs.Claim(t.Context(), "cloud", nil); ok {
		t.Fatal("claimed run was claimed again")
	}
	if _, err := f.db.Exec(t.Context(), "UPDATE runs SET claimed_until = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	second, ok, err := f.runs.Claim(t.Context(), "cloud", nil)
	if err != nil || !ok || second.ID != runID {
		t.Fatal(second, ok, err)
	}
	if _, ok, err := f.runs.Begin(t.Context(), first, "k1", "a"); ok || err != nil {
		t.Fatalf("stale claim started the run: %v", err)
	}
	if _, ok, err := f.runs.Begin(t.Context(), second, "k2", "b"); !ok || err != nil {
		t.Fatalf("fresh claim did not start: %v", err)
	}
}

func TestLostRunIsCorrected(t *testing.T) {
	f := start(t)
	sch := f.schedule(t, f.scenario(id.New()), "cloud")
	f.due(t, sch, 0)
	agent := f.agent(agentKey("k1", nil, nil))
	job, err := acquire(t, agent, "cloud", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(t.Context(), "UPDATE runs SET lease_until = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	if err := f.runs.Expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := f.get(t, job.GetRunId()); r.GetStatus() != v1.RunStatus_RUN_STATUS_LOST || r.GetReason() != "agent stopped responding" {
		t.Fatalf("run %v", r)
	}
	if _, err := agent.RenewJob(t.Context(), &v1.RenewJobRequest{RunId: job.GetRunId()}); err != nil {
		t.Fatalf("agent is back: %v", err)
	}
	if s := f.get(t, job.GetRunId()).GetStatus(); s != v1.RunStatus_RUN_STATUS_LOST {
		t.Fatalf("renewal changed the status to %v", s)
	}
	if err := complete(t, agent, job.GetRunId(), v1.Outcome_OUTCOME_EXITED, 0); err != nil {
		t.Fatal(err)
	}
	got := watch(t, f, 0, 2)
	if got[0].GetRun().GetStatus() != v1.RunStatus_RUN_STATUS_LOST || got[1].GetRun().GetStatus() != v1.RunStatus_RUN_STATUS_PASSED ||
		got[0].GetRun().GetRevision() >= got[1].GetRun().GetRevision() {
		t.Fatalf("journal %v", got)
	}
}

func watch(t *testing.T, f *fixture, after int64, n int) []*v1.WatchFinishedResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, err := canaryguardv1connect.NewRunServiceClient(f.Service()).WatchFinished(ctx, &v1.WatchFinishedRequest{After: after})
	if err != nil {
		t.Fatal(err)
	}
	var out []*v1.WatchFinishedResponse
	for len(out) < n {
		msg, err := stream.Receive()
		if err != nil {
			t.Fatalf("after %d records: %v", len(out), err)
		}
		out = append(out, msg)
	}
	return out
}

// Читатель переподключается посреди параллельных завершений и всё равно видит
// каждую запись один раз.
func TestJournalLosesNothing(t *testing.T) {
	f := start(t)
	scenario := f.scenario(id.New())
	const total = 60
	for range total {
		f.start(t, scenario, "cloud")
	}
	agent := f.agent(agentKey("k1", nil, nil))
	var wg sync.WaitGroup
	var left atomic.Int32
	left.Store(total)
	for range 6 {
		wg.Go(func() {
			for left.Add(-1) >= 0 {
				job, err := acquire(t, agent, "cloud", 10*time.Second)
				if err != nil || job == nil {
					t.Errorf("%v, %v", job, err)
					return
				}
				if err := complete(t, agent, job.GetRunId(), v1.Outcome_OUTCOME_EXITED, 0); err != nil {
					t.Error(err)
				}
			}
		})
	}
	seen := map[string]bool{}
	var after int64
	for len(seen) < total {
		for _, rec := range watch(t, f, after, min(7, total-len(seen))) {
			if rec.GetPosition() <= after || seen[rec.GetRun().GetId()] {
				t.Fatalf("record %d after %d, run %s again", rec.GetPosition(), after, rec.GetRun().GetId())
			}
			after = rec.GetPosition()
			seen[rec.GetRun().GetId()] = true
		}
	}
	wg.Wait()
}

func TestJobArrivesAtOnce(t *testing.T) {
	f := start(t)
	scenario := f.scenario(id.New())
	agent := f.agent(agentKey("k1", nil, nil))
	got := make(chan time.Time, 1)
	go func() {
		if job, err := acquire(t, agent, "cloud", 10*time.Second); err == nil && job != nil {
			got <- time.Now()
		}
		close(got)
	}()
	time.Sleep(300 * time.Millisecond)
	f.start(t, scenario, "cloud")
	queued := time.Now()
	if at, ok := <-got; !ok || at.Sub(queued) > 500*time.Millisecond {
		t.Fatalf("job came %v after it was queued", at.Sub(queued))
	}
}

// Долгий запуск не даёт стартовать новым, даже если между ними уже был
// пропущенный: смотреть надо на живой запуск, а не на последний.
func TestOverlap(t *testing.T) {
	f := start(t)
	sch := f.schedule(t, f.scenario(id.New()), "cloud")
	agent := f.agent(agentKey("k1", nil, nil))
	f.due(t, sch, 3*time.Minute)
	job, err := acquire(t, agent, "cloud", 5*time.Second)
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	// Сроки сдвигаем руками: уникальность не даёт завести два запуска на один.
	tick := func(minute int) {
		t.Helper()
		if _, err := f.db.Exec(t.Context(), "UPDATE runs SET scheduled_at = scheduled_at - interval '1 day' * (1000 + 7 * $1)", minute); err != nil {
			t.Fatal(err)
		}
		f.due(t, sch, 0)
	}
	tick(1)
	tick(2)
	if err := complete(t, agent, job.GetRunId(), v1.Outcome_OUTCOME_EXITED, 0); err != nil {
		t.Fatal(err)
	}
	tick(3)
	tick(4) // прошлый так и не взяли
	want := []string{
		"PASSED", "SKIPPED previous run is still going", "SKIPPED previous run is still going",
		"SKIPPED not picked up before the next run", "QUEUED",
	}
	if got := f.history(t, sch); !slices.Equal(got, want) {
		t.Fatalf("runs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDowntimeMakesOneRun(t *testing.T) {
	f := start(t)
	sch := f.schedule(t, f.scenario(id.New()), "cloud")
	f.due(t, sch, time.Hour)
	if got := f.history(t, sch); !slices.Equal(got, []string{"QUEUED"}) {
		t.Fatalf("runs %q", got)
	}
	var age, next time.Duration
	if err := f.db.QueryRow(t.Context(), "SELECT now() - r.scheduled_at, s.next_run_at - now() FROM runs r, schedules s").Scan(&age, &next); err != nil {
		t.Fatal(err)
	}
	if age > time.Minute || next <= 0 || next > time.Minute {
		t.Fatalf("scheduled %v ago, next in %v", age, next)
	}
}

func TestDatabaseForbidsSecondActiveRun(t *testing.T) {
	f := start(t)
	sch := f.schedule(t, f.scenario(id.New()), "cloud")
	f.due(t, sch, 0)
	_, err := f.db.Exec(t.Context(), `INSERT INTO runs (id, project_id, scenario_id, schedule_id, pool, status, scheduled_at)
		SELECT gen_random_uuid(), project_id, scenario_id, schedule_id, pool, 'RUNNING', now() + interval '1 day' FROM runs`)
	if err == nil {
		t.Fatal("second active run was accepted")
	}
}

func TestNobodyPicksUp(t *testing.T) {
	f := start(t)
	r := f.start(t, f.scenario(id.New()), "empty")
	if _, err := f.db.Exec(t.Context(), "UPDATE runs SET created_at = now() - interval '6 minutes'"); err != nil {
		t.Fatal(err)
	}
	if err := f.runs.Expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, r); got.GetStatus() != v1.RunStatus_RUN_STATUS_SKIPPED || got.GetReason() != "no agent picked it up in 5 min" {
		t.Fatalf("run %v", got)
	}
}

func TestStartRunIsIdempotent(t *testing.T) {
	f := start(t)
	p := id.New()
	s, other := f.scenario(p), f.scenario(p)
	client := canaryguardv1connect.NewRunServiceClient(f.As(rpctest.User))
	call := func(scenario, request string) (string, error) {
		resp, err := client.StartRun(t.Context(), &v1.StartRunRequest{ScenarioId: scenario, Pool: "cloud", RequestId: request})
		return resp.GetRun().GetId(), err
	}
	first, err := call(s, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := call(s, "r1"); err != nil || again != first {
		t.Fatalf("repeat gave %s, %v, want %s", again, err, first)
	}
	_, err = call(other, "r1")
	rpctest.WantCode(t, err, connect.CodeAlreadyExists)
	if second, err := call(s, ""); err != nil || second == first {
		t.Fatalf("%s, %v", second, err)
	}
}

func TestDeletedScenarioDisablesSchedule(t *testing.T) {
	f := start(t)
	p := id.New()
	s := f.scenario(p)
	sch := f.schedule(t, s, "cloud")
	f.due(t, sch, 0)
	f.control.set(func(c *control) { delete(c.projects, s) })
	if job, err := acquire(t, f.agent(agentKey("k1", nil, nil)), "cloud", 1500*time.Millisecond); job != nil || err != nil {
		t.Fatalf("%v, %v", job, err)
	}
	f.due(t, sch, 0)
	if got := f.history(t, sch); !slices.Equal(got, []string{"ERROR scenario was deleted"}) {
		t.Fatalf("runs %q", got)
	}
	list, err := canaryguardv1connect.NewScheduleServiceClient(f.As(rpctest.User)).ListSchedules(t.Context(), &v1.ListSchedulesRequest{ProjectId: p})
	if err != nil || len(list.GetSchedules()) != 1 || list.GetSchedules()[0].GetEnabled() || list.GetSchedules()[0].GetDisabledReason() != "scenario was deleted" {
		t.Fatalf("%v, %v", list, err)
	}
}

func TestMissingSecretFailsTheRun(t *testing.T) {
	f := start(t)
	r := f.start(t, f.scenario(id.New()), "cloud")
	f.control.set(func(c *control) { c.fail = connect.NewError(connect.CodeInvalidArgument, "secret PASS is not set") })
	if job, err := acquire(t, f.agent(agentKey("k1", nil, nil)), "cloud", 1500*time.Millisecond); job != nil || err != nil {
		t.Fatalf("%v, %v", job, err)
	}
	if got := f.get(t, r); got.GetStatus() != v1.RunStatus_RUN_STATUS_ERROR || got.GetReason() != "secret PASS is not set" {
		t.Fatalf("run %v", got)
	}
}

func TestScheduleEditing(t *testing.T) {
	f := start(t)
	p := id.New()
	sch := f.schedule(t, f.scenario(p), "cloud")
	client := canaryguardv1connect.NewScheduleServiceClient(f.As(rpctest.User))
	resp, err := client.UpdateSchedule(t.Context(), &v1.UpdateScheduleRequest{Id: sch, Cron: "0 0 1 1 *", Timezone: "Europe/Moscow", Pool: "fog", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if s := resp.GetSchedule(); s.GetPool() != "fog" || s.GetEnabled() || s.GetNextRunAt().AsTime().UTC().Hour() != 21 {
		t.Fatalf("schedule %v", s)
	}
	foreign := canaryguardv1connect.NewScheduleServiceClient(f.As(rpctest.Key("k", []string{id.New()}, auth.SchedulesRead, auth.SchedulesWrite)))
	_, err = foreign.DeleteSchedule(t.Context(), &v1.DeleteScheduleRequest{Id: sch})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	_, err = foreign.ListSchedules(t.Context(), &v1.ListSchedulesRequest{ProjectId: p})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	if _, err := client.DeleteSchedule(t.Context(), &v1.DeleteScheduleRequest{Id: sch}); err != nil {
		t.Fatal(err)
	}
	_, err = client.DeleteSchedule(t.Context(), &v1.DeleteScheduleRequest{Id: sch})
	rpctest.WantCode(t, err, connect.CodeNotFound)

	preview, err := client.PreviewSchedule(t.Context(), &v1.PreviewScheduleRequest{Cron: "*/5 * * * *"})
	if err != nil || len(preview.GetNextRuns()) != 3 || preview.GetNextRuns()[2].AsTime().Sub(preview.GetNextRuns()[0].AsTime()) != 10*time.Minute {
		t.Fatalf("%v, %v", preview, err)
	}
	_, err = client.PreviewSchedule(t.Context(), &v1.PreviewScheduleRequest{Cron: "nope"})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}

func TestListRunsPagesAndFilters(t *testing.T) {
	f := start(t)
	p := id.New()
	s, other := f.scenario(p), f.scenario(p)
	var want []string
	for i := range 5 {
		r := f.start(t, s, "cloud")
		want = append([]string{r}, want...)
		if i == 2 {
			f.start(t, other, "cloud")
		}
	}
	client := canaryguardv1connect.NewRunServiceClient(f.As(rpctest.User))
	var got []string
	token := ""
	for page := 0; ; page++ {
		resp, err := client.ListRuns(t.Context(), &v1.ListRunsRequest{ProjectId: p, ScenarioId: s, PageSize: 2, PageToken: token, Statuses: []v1.RunStatus{v1.RunStatus_RUN_STATUS_QUEUED}})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range resp.GetRuns() {
			got = append(got, r.GetId())
		}
		if token = resp.GetNextPageToken(); token == "" {
			break
		}
		if page > 5 {
			t.Fatal("pages never end")
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	resp, err := client.ListRuns(t.Context(), &v1.ListRunsRequest{ProjectId: p, Statuses: []v1.RunStatus{v1.RunStatus_RUN_STATUS_PASSED}})
	if err != nil || len(resp.GetRuns()) != 0 {
		t.Fatalf("%v, %v", resp, err)
	}
	_, err = client.ListRuns(t.Context(), &v1.ListRunsRequest{ProjectId: p, PageToken: "x"})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}

func TestListAgents(t *testing.T) {
	f := start(t)
	agent := f.agent(agentKey("k1", nil, nil))
	for _, pool := range []string{"cloud", "fog"} {
		if _, err := acquire(t, agent, pool, 200*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	names := func(p auth.Principal) string {
		t.Helper()
		resp, err := f.agent(p).ListAgents(t.Context(), &v1.ListAgentsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range resp.GetAgents() {
			out = append(out, a.GetPool()+"/"+a.GetName())
		}
		return strings.Join(out, " ")
	}
	if got := names(rpctest.User); got != "cloud/laptop fog/laptop" {
		t.Errorf("user sees %q", got)
	}
	limited := rpctest.Key("k", []string{id.New()}, auth.RunsRead)
	if got := names(limited); got != "" {
		t.Errorf("project key sees %q", got)
	}
	limited.Pools = []string{"fog"}
	if got := names(limited); got != "fog/laptop" {
		t.Errorf("pool key sees %q", got)
	}
}

// Тик и отчёты агентов берут одни и те же строки. Если порядок блокировок
// разойдётся, база найдёт тупик и вернёт ошибку.
func TestTickAndReportsDoNotDeadlock(t *testing.T) {
	f := start(t)
	agent := f.agent(agentKey("k1", nil, nil))
	const schedules = 12
	for i := range schedules {
		f.schedule(t, f.scenario(id.New()), fmt.Sprint("p", i))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for ctx.Err() == nil {
				_, err := f.db.Exec(ctx, "UPDATE schedules SET next_run_at = now(); UPDATE runs SET scheduled_at = scheduled_at - interval '1 day' * random() * 1000")
				if err == nil {
					err = f.schedules.Tick(ctx)
				}
				if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("tick: %v", err)
				}
			}
		})
	}
	for i := range schedules {
		wg.Go(func() {
			for ctx.Err() == nil {
				resp, err := agent.AcquireJob(ctx, &v1.AcquireJobRequest{Agent: "a", Pool: fmt.Sprint("p", i)})
				if err != nil || resp.GetJob() == nil {
					continue
				}
				if err := complete(t, agent, resp.GetJob().GetRunId(), v1.Outcome_OUTCOME_EXITED, 0); err != nil && ctx.Err() == nil {
					t.Errorf("complete: %v", err)
				}
			}
		})
	}
	wg.Wait()
}
