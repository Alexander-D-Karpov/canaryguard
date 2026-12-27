package stand

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/id"
)

func Smoke(ctx context.Context, c *Client, pool string, say func(string)) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	step := func(name string, do func() error) {
		if err != nil {
			return
		}
		began := time.Now()
		if err = do(); err != nil {
			err = fmt.Errorf("%s: %w", name, err)
			return
		}
		say(fmt.Sprintf("ok  %-34s %s", name, time.Since(began).Round(time.Millisecond)))
	}
	var project, scenario, plan string
	step("create a project", func() error {
		made, err := c.Projects.CreateProject(ctx, &v1.CreateProjectRequest{Name: "Smoke " + id.New()[:13]})
		project = made.GetProject().GetId()
		return err
	})
	defer func() {
		after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if plan != "" {
			_, _ = c.Schedules.DeleteSchedule(after, &v1.DeleteScheduleRequest{Id: plan})
		}
		if project != "" {
			_, _ = c.Projects.DeleteProject(after, &v1.DeleteProjectRequest{Id: project})
		}
	}()
	step("create a scenario", func() error {
		made, err := c.Scenarios.CreateScenario(ctx, &v1.CreateScenarioRequest{ProjectId: project, Name: "Checkout", Spec: &v1.ScenarioSpec{
			Image: "canaryguard/canary-http:local", Env: map[string]string{"TARGET_URL": ShopURL},
			Limits: &v1.Limits{CpuMillis: 1000, MemoryMb: 128, Pids: 32}, Timeout: durationpb.New(time.Minute),
		}})
		scenario = made.GetScenario().GetId()
		return err
	})
	step("schedule it every minute", func() error {
		made, err := c.Schedules.CreateSchedule(ctx, &v1.CreateScheduleRequest{ScenarioId: scenario, Cron: "* * * * *", Timezone: "UTC", Pool: pool})
		plan = made.GetSchedule().GetId()
		return err
	})
	var run string
	step("wait for the schedule to fire", func() error {
		for {
			list, err := c.Runs.ListRuns(ctx, &v1.ListRunsRequest{ProjectId: project, ScenarioId: scenario})
			if err != nil {
				return err
			}
			if runs := list.GetRuns(); len(runs) > 0 {
				run = runs[len(runs)-1].GetId()
				return nil
			}
			if err := backoff.Sleep(ctx, 500*time.Millisecond); err != nil {
				return fmt.Errorf("no run appeared: %w", err)
			}
		}
	})
	step("watch the run live", func() error {
		steps, lines := 0, 0
		var last *v1.Run
		if err := c.Watch(ctx, run, 0, func(m *v1.WatchRunResponse) bool {
			switch e := m.GetEvent().GetEvent(); {
			case e.GetStepPass() != nil:
				steps++
			case e.GetLogChunk() != nil:
				lines++
			}
			last = m.GetFinished()
			return last == nil
		}); err != nil {
			return err
		}
		if last.GetStatus() != v1.RunStatus_RUN_STATUS_PASSED || steps != 7 || lines == 0 {
			return fmt.Errorf("got %v (%s), %d steps, %d log lines, want PASSED, 7 steps and some lines", last.GetStatus(), last.GetReason(), steps, lines)
		}
		return nil
	})
	return err
}
