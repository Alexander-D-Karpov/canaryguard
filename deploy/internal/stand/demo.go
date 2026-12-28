package stand

import (
	"context"
	"fmt"
	"os"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

type sample struct {
	name    string
	image   string
	env     map[string]string
	memory  int32
	pids    int32
	timeout time.Duration
	silence time.Duration
	cron    string
}

const (
	ShopURL  = "http://shop:8000"
	secret   = "SHOP_PASSWORD"
	password = "demo-password"
)

// Image выбирает тот же тег, с которым Compose собрал образ для этого стенда.
func Image(name string) string {
	tag := os.Getenv("CG_IMAGE_TAG")
	if tag == "" {
		tag = "local"
	}
	return "canaryguard/" + name + ":" + tag
}

func samples(browser bool) []sample {
	shop := func(more map[string]string) map[string]string {
		env := map[string]string{"TARGET_URL": ShopURL}
		for k, v := range more {
			env[k] = v
		}
		return env
	}
	list := []sample{
		{name: "Checkout", image: "canary-http", env: shop(map[string]string{secret: "${secret:" + secret + "}", "STEP_DELAY": "1"}), memory: 128, pids: 32, timeout: time.Minute, silence: 30 * time.Second, cron: "* * * * *"},
		{name: "Quick check", image: "canary-http", env: shop(nil), memory: 128, pids: 32, timeout: time.Minute, silence: 20 * time.Second, cron: "*/5 * * * *"},
		{name: "Slow checkout", image: "canary-http", env: shop(map[string]string{"STEP_DELAY": "8"}), memory: 128, pids: 32, timeout: 3 * time.Minute, silence: 30 * time.Second},
		{name: "Out of memory", image: "canary-oom", memory: 64, pids: 32, timeout: time.Minute, silence: 20 * time.Second},
		{name: "Hangs", image: "canary-hang", memory: 64, pids: 32, timeout: time.Minute, silence: 15 * time.Second},
	}
	if browser {
		list = append(list, sample{name: "Checkout in a browser", image: "canary-browser", env: shop(nil), memory: 1024, pids: 256, timeout: 2 * time.Minute, silence: time.Minute, cron: "*/5 * * * *"})
	}
	return list
}

func Demo(ctx context.Context, c *Client, pool string, browser bool, say func(string)) error {
	project, err := c.Project(ctx, demoProject, "")
	if err != nil {
		return err
	}
	secrets, err := c.Secrets.ListSecrets(ctx, &v1.ListSecretsRequest{ProjectId: project.GetId()})
	if err != nil {
		return err
	}
	if len(secrets.GetSecrets()) == 0 {
		if _, err := c.Secrets.PutSecret(ctx, &v1.PutSecretRequest{ProjectId: project.GetId(), Name: secret, Value: password}); err != nil {
			return err
		}
	}
	existing, err := c.Scenarios.ListScenarios(ctx, &v1.ListScenariosRequest{ProjectId: project.GetId()})
	if err != nil {
		return err
	}
	ids := map[string]string{}
	for _, s := range existing.GetScenarios() {
		ids[s.GetName()] = s.GetId()
	}
	plans, err := c.Schedules.ListSchedules(ctx, &v1.ListSchedulesRequest{ProjectId: project.GetId()})
	if err != nil {
		return err
	}
	planned := map[string]bool{}
	for _, s := range plans.GetSchedules() {
		planned[s.GetScenarioId()] = true
	}
	for _, s := range samples(browser) {
		if ids[s.name] == "" {
			made, err := c.Scenarios.CreateScenario(ctx, &v1.CreateScenarioRequest{ProjectId: project.GetId(), Name: s.name, Spec: s.spec()})
			if err != nil {
				return fmt.Errorf("scenario %s: %w", s.name, err)
			}
			ids[s.name] = made.GetScenario().GetId()
			say("added scenario " + s.name)
		}
		if s.cron != "" && !planned[ids[s.name]] {
			if _, err := c.Schedules.CreateSchedule(ctx, &v1.CreateScheduleRequest{ScenarioId: ids[s.name], Cron: s.cron, Timezone: "Europe/Moscow", Pool: pool}); err != nil {
				return fmt.Errorf("schedule of %s: %w", s.name, err)
			}
			say("scheduled " + s.name)
		}
	}
	return nil
}

func (s sample) spec() *v1.ScenarioSpec {
	return &v1.ScenarioSpec{
		Image: Image(s.image), Env: s.env,
		Limits:  &v1.Limits{CpuMillis: 1000, MemoryMb: s.memory, Pids: s.pids},
		Timeout: durationpb.New(s.timeout), SilenceTimeout: durationpb.New(s.silence),
	}
}
