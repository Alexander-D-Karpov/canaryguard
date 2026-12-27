package e2e

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/deploy/internal/stand"
)

type Config struct {
	Client     *stand.Client
	Pool       string
	ShopURL    string // магазин, каким его видит проверяющий
	Project    string // имя проекта Compose
	PrivateKey string
	Only       string
}

type suite struct {
	Config
	*stand.Client
	machine *machine
	hooks   *receiver
}

type check struct {
	number int
	name   string
	limit  time.Duration
	run    func(context.Context, *suite) error
}

// Первые идут одновременно, остальные ломают общее и потому по очереди.
var together = []check{
	{1, "scheduled run passes, steps, log and file are visible", 4 * time.Minute, scheduledRun},
	{2, "live stream survives reconnects without gaps or repeats", 2 * time.Minute, liveStream},
	{4, "memory limit gives ERROR, silence gives TIMED_OUT", 3 * time.Minute, badCanaries},
	{10, "agent key of one project gets no jobs of another", 2 * time.Minute, foreignJobs},
	{11, "a run longer than its schedule: next ones are SKIPPED", 6 * time.Minute, overlap},
	{12, "key with runs:read sees one project and starts nothing", time.Minute, keyRights},
	{13, "schedule of a deleted project turns itself off", 3 * time.Minute, deletedProject},
}

var alone = []check{
	{3, "broken payment fails Pay and sends an alert, then a recovery", 8 * time.Minute, alerts},
	{7, "dead shop gives FAILED, not LOST", 2 * time.Minute, deadShop},
	{5, "30 s without the network: one run, every event arrives", 4 * time.Minute, shortOutage},
	{6, "100 s without the network: LOST, then the real result", 5 * time.Minute, longOutage},
	{8, "killed agent: LOST in a minute, then a clean restart", 5 * time.Minute, killedAgent},
	{9, "history and S3 stop for a while, nothing is lost", 6 * time.Minute, storageOutage},
	{14, "availability equals a count over the list of runs", time.Minute, availability},
}

func Run(ctx context.Context, cfg Config, say func(string)) error {
	m, err := newMachine(cfg.Project)
	if err != nil {
		return err
	}
	defer m.close()
	hooks, err := listen()
	if err != nil {
		return err
	}
	defer hooks.close()
	s := &suite{Config: cfg, Client: cfg.Client, machine: m, hooks: hooks}

	var mu sync.Mutex
	var failed []string
	do := func(c check) {
		if cfg.Only != "" && !slices.Contains(strings.Split(cfg.Only, ","), fmt.Sprint(c.number)) {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, c.limit)
		defer cancel()
		began := time.Now()
		err := c.run(ctx, s)
		mu.Lock()
		defer mu.Unlock()
		took := time.Since(began).Round(time.Second)
		if err != nil {
			failed = append(failed, fmt.Sprint(c.number))
			say(fmt.Sprintf("FAIL %2d. %s, %v\n         %v", c.number, c.name, took, err))
			return
		}
		say(fmt.Sprintf("ok   %2d. %s, %v", c.number, c.name, took))
	}
	var wg sync.WaitGroup
	for _, c := range together {
		wg.Go(func() { do(c) })
	}
	wg.Wait()
	for _, c := range alone {
		do(c)
	}
	if len(failed) > 0 {
		return fmt.Errorf("failed checks: %s", strings.Join(failed, ", "))
	}
	return ctx.Err()
}

type scene struct {
	*suite
	project, scenario string
}

type spec struct {
	image    string
	env      map[string]string
	memory   int32
	timeout  time.Duration
	silence  time.Duration
	schedule string
	pool     string
}

func (s *suite) scene(ctx context.Context, name string, sp spec) (*scene, error) {
	project, err := s.Projects.CreateProject(ctx, &v1.CreateProjectRequest{Name: name + " " + id.New()[9:18]})
	if err != nil {
		return nil, err
	}
	out := &scene{suite: s, project: project.GetProject().GetId()}
	if sp.memory == 0 {
		sp.memory = 128
	}
	if sp.timeout == 0 {
		sp.timeout = 2 * time.Minute
	}
	if sp.silence == 0 {
		sp.silence = time.Minute
	}
	if sp.pool == "" {
		sp.pool = s.Pool
	}
	made, err := s.Scenarios.CreateScenario(ctx, &v1.CreateScenarioRequest{ProjectId: out.project, Name: name, Spec: &v1.ScenarioSpec{
		Image: "canaryguard/" + sp.image + ":local", Env: sp.env,
		Limits:  &v1.Limits{CpuMillis: 1000, MemoryMb: sp.memory, Pids: 32},
		Timeout: durationpb.New(sp.timeout), SilenceTimeout: durationpb.New(sp.silence),
	}})
	if err != nil {
		return nil, err
	}
	out.scenario = made.GetScenario().GetId()
	if sp.schedule != "" {
		if _, err := s.Schedules.CreateSchedule(ctx, &v1.CreateScheduleRequest{ScenarioId: out.scenario, Cron: sp.schedule, Timezone: "UTC", Pool: sp.pool}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// close выключает расписания: проверка кончилась, а стенд ещё нужен.
func (s *scene) close(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	list, err := s.Schedules.ListSchedules(ctx, &v1.ListSchedulesRequest{ProjectId: s.project})
	if err != nil {
		return
	}
	for _, p := range list.GetSchedules() {
		_, _ = s.Schedules.DeleteSchedule(ctx, &v1.DeleteScheduleRequest{Id: p.GetId()})
	}
}

func shopEnv(more map[string]string) map[string]string {
	env := map[string]string{"TARGET_URL": stand.ShopURL}
	for k, v := range more {
		env[k] = v
	}
	return env
}

func (s *scene) start(ctx context.Context) (string, error) {
	resp, err := s.Runs.StartRun(ctx, &v1.StartRunRequest{ScenarioId: s.scenario, Pool: s.Pool, RequestId: id.New()})
	return resp.GetRun().GetId(), err
}

func (s *scene) runs(ctx context.Context) ([]*v1.Run, error) {
	resp, err := s.Runs.ListRuns(ctx, &v1.ListRunsRequest{ProjectId: s.project, ScenarioId: s.scenario, PageSize: 200})
	return resp.GetRuns(), err
}

// eventually ждёт, пока ok вернёт true. Ошибка ok не конец: сервис мог как раз
// перезапускаться.
func eventually(ctx context.Context, what string, ok func() (bool, error)) error {
	var last error
	for {
		done, err := ok()
		if done {
			return nil
		}
		if err != nil {
			last = err
		}
		if backoff.Sleep(ctx, 500*time.Millisecond) != nil {
			return errors.Join(fmt.Errorf("never happened: %s", what), last)
		}
	}
}

func (s *suite) status(ctx context.Context, run string, want ...v1.RunStatus) (*v1.Run, error) {
	var got *v1.Run
	err := eventually(ctx, fmt.Sprintf("run %s is %v", run, want), func() (bool, error) {
		resp, err := s.Runs.GetRun(ctx, &v1.GetRunRequest{Id: run})
		got = resp.GetRun()
		return slices.Contains(want, got.GetStatus()), err
	})
	if err != nil {
		return got, fmt.Errorf("%w, it is %v (%s)", err, got.GetStatus(), got.GetReason())
	}
	return got, nil
}

func expect(ok bool, format string, args ...any) error {
	if ok {
		return nil
	}
	return fmt.Errorf(format, args...)
}
