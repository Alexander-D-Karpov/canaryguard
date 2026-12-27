package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/deploy/internal/stand"
)

const (
	passed   = v1.RunStatus_RUN_STATUS_PASSED
	failed   = v1.RunStatus_RUN_STATUS_FAILED
	timedOut = v1.RunStatus_RUN_STATUS_TIMED_OUT
	broken   = v1.RunStatus_RUN_STATUS_ERROR
	lost     = v1.RunStatus_RUN_STATUS_LOST
	skipped  = v1.RunStatus_RUN_STATUS_SKIPPED
	running  = v1.RunStatus_RUN_STATUS_RUNNING
	queued   = v1.RunStatus_RUN_STATUS_QUEUED
)

const everyMinute = "* * * * *"

func scheduledRun(ctx context.Context, s *suite) error {
	sc, err := s.scene(ctx, "Scheduled", spec{image: "canary-http", env: shopEnv(nil), schedule: everyMinute})
	if err != nil {
		return err
	}
	defer sc.close(ctx)
	var run *v1.Run
	if err := eventually(ctx, "a scheduled run passed", func() (bool, error) {
		runs, err := sc.runs(ctx)
		if len(runs) > 0 {
			run = runs[len(runs)-1]
		}
		return run.GetStatus() == passed, err
	}); err != nil {
		return fmt.Errorf("%w, the run is %v (%s)", err, run.GetStatus(), run.GetReason())
	}
	steps, err := s.History.ListSteps(ctx, &v1.ListStepsRequest{RunId: run.GetId()})
	if err != nil || len(steps.GetSteps()) != 7 || steps.GetSteps()[5].GetName() != "Pay" {
		return fmt.Errorf("steps %v, %w", steps.GetSteps(), err)
	}
	logs, err := s.History.ListLogs(ctx, &v1.ListLogsRequest{RunId: run.GetId()})
	if err != nil || len(logs.GetLines()) < 8 {
		return fmt.Errorf("%d log lines, %w", len(logs.GetLines()), err)
	}
	return eventually(ctx, "receipt.json can be downloaded", func() (bool, error) {
		text, err := s.download(ctx, run.GetId(), "receipt.json")
		return strings.Contains(text, `"status": "paid"`), err
	})
}

func (s *suite) download(ctx context.Context, run, name string) (string, error) {
	files, err := s.History.ListFiles(ctx, &v1.ListFilesRequest{RunId: run})
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(files.GetFiles(), func(f *v1.File) bool { return f.GetName() == name })
	if i < 0 {
		return "", fmt.Errorf("no file %s yet", name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+files.GetFiles()[i].GetUrl(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.Credential)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), errors.Join(err, expect(resp.StatusCode == http.StatusOK, "download: %s", resp.Status))
}

func liveStream(ctx context.Context, s *suite) error {
	sc, err := s.scene(ctx, "Live", spec{image: "canary-http", env: shopEnv(map[string]string{"STEP_DELAY": "1.5"})})
	if err != nil {
		return err
	}
	run, err := sc.start(ctx)
	if err != nil {
		return err
	}
	steady, jumpy := follow(ctx, s.Client, run, 0), follow(ctx, s.Client, run, 3)
	if err := eventually(ctx, "steps come while the run goes on", func() (bool, error) {
		steady.mu.Lock()
		defer steady.mu.Unlock()
		return len(steady.passed) >= 2 && len(steady.results) == 0, nil
	}); err != nil {
		return err
	}
	if err := eventually(ctx, "both streams got the result and the file", func() (bool, error) {
		return steady.final() != nil && jumpy.final() != nil && len(steady.files) == 1 && len(jumpy.files) == 1, nil
	}); err != nil {
		return err
	}
	if err := errors.Join(steady.complete(), jumpy.complete()); err != nil {
		return err
	}
	return errors.Join(
		expect(slices.Equal(steady.ids, jumpy.ids), "streams differ: %d and %d events", len(steady.ids), len(jumpy.ids)),
		expect(steady.lag < 3*time.Second, "an event reached the page %v late", steady.lag),
		expect(jumpy.reconnect >= 5, "only %d reconnects", jumpy.reconnect),
		expect(steady.final().GetStatus() == passed, "result %v", steady.final().GetStatus()))
}

func badCanaries(ctx context.Context, s *suite) error {
	var g errgroup.Group
	for _, tc := range []struct {
		image, reason string
		status        v1.RunStatus
	}{
		{"canary-oom", "out of memory, the limit is 64 MB", broken},
		{"canary-hang", "no activity for 15 s", timedOut},
	} {
		g.Go(func() error {
			sc, err := s.scene(ctx, tc.image, spec{image: tc.image, memory: 64, silence: 15 * time.Second})
			if err != nil {
				return err
			}
			run, err := sc.start(ctx)
			if err != nil {
				return err
			}
			got, err := s.status(ctx, run, passed, failed, timedOut, broken, lost)
			if err != nil {
				return err
			}
			return expect(got.GetStatus() == tc.status && got.GetReason() == tc.reason, "%s: %v (%s)", tc.image, got.GetStatus(), got.GetReason())
		})
	}
	return g.Wait()
}

func foreignJobs(ctx context.Context, s *suite) error {
	pool := "e2e-" + strings.ToLower(id.New()[24:])
	theirs, err := s.scene(ctx, "Theirs", spec{image: "canary-http", env: map[string]string{"PASSWORD": "${secret:MISSING}"}})
	if err != nil {
		return err
	}
	ours, err := s.scene(ctx, "Ours", spec{image: "canary-http"})
	if err != nil {
		return err
	}
	start := func(sc *scene) (string, error) {
		resp, err := s.Runs.StartRun(ctx, &v1.StartRunRequest{ScenarioId: sc.scenario, Pool: pool})
		return resp.GetRun().GetId(), err
	}
	// Чужое задание старше. Секрета в нём нет: если scheduler попробует его
	// раскрыть, запуск станет ERROR, и мы это увидим.
	foreign, err := start(theirs)
	if err != nil {
		return err
	}
	own, err := start(ours)
	if err != nil {
		return err
	}
	key, err := s.Keys.CreateKey(ctx, &v1.CreateKeyRequest{Name: "e2e " + pool, Grant: &v1.Grant{
		Scopes: []string{string(auth.JobsExecute)}, ProjectIds: []string{ours.project}, Pools: []string{pool},
	}})
	if err != nil {
		return err
	}
	agent := stand.As(s.URL, key.GetSecret())
	job, err := agent.Agents.AcquireJob(ctx, &v1.AcquireJobRequest{Agent: "e2e", Pool: pool})
	if err != nil {
		return err
	}
	if job.GetJob().GetRunId() != own {
		return fmt.Errorf("got job %q, want %s", job.GetJob().GetRunId(), own)
	}
	_, err = agent.Agents.AcquireJob(ctx, &v1.AcquireJobRequest{Agent: "e2e", Pool: "cloud"})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		return fmt.Errorf("another pool: %v, want permission denied", err)
	}
	if _, err := agent.Agents.CompleteJob(ctx, &v1.CompleteJobRequest{RunId: own, Outcome: v1.Outcome_OUTCOME_EXITED, StartedAt: timestamppb.Now(), FinishedAt: timestamppb.Now()}); err != nil {
		return err
	}
	again, err := agent.Agents.AcquireJob(ctx, &v1.AcquireJobRequest{Agent: "e2e", Pool: pool})
	if err != nil || again.GetJob() != nil {
		return fmt.Errorf("second job %v, %w", again.GetJob().GetRunId(), err)
	}
	got, err := s.Runs.GetRun(ctx, &v1.GetRunRequest{Id: foreign})
	return errors.Join(err, expect(got.GetRun().GetStatus() == queued, "foreign run is %v (%s)", got.GetRun().GetStatus(), got.GetRun().GetReason()))
}

func overlap(ctx context.Context, s *suite) error {
	// Молчит 150 секунд: захватывает не меньше двух следующих сроков.
	sc, err := s.scene(ctx, "Overlap", spec{image: "canary-hang", memory: 64, timeout: 150 * time.Second, silence: 150 * time.Second, schedule: everyMinute})
	if err != nil {
		return err
	}
	defer sc.close(ctx)
	return eventually(ctx, "one long run and two skipped ones", func() (bool, error) {
		runs, err := sc.runs(ctx)
		slices.Reverse(runs)
		if len(runs) < 3 {
			return false, err
		}
		if runs[0].GetStatus() == skipped {
			return false, fmt.Errorf("the first run is skipped: %s", runs[0].GetReason())
		}
		return runs[1].GetStatus() == skipped && runs[2].GetStatus() == skipped, nil
	})
}

func keyRights(ctx context.Context, s *suite) error {
	mine, err := s.scene(ctx, "Mine", spec{image: "canary-http"})
	if err != nil {
		return err
	}
	other, err := s.scene(ctx, "Other", spec{image: "canary-http"})
	if err != nil {
		return err
	}
	made, err := s.Keys.CreateKey(ctx, &v1.CreateKeyRequest{Name: "e2e reader " + id.New(), Grant: &v1.Grant{Scopes: []string{string(auth.RunsRead)}, ProjectIds: []string{mine.project}}})
	if err != nil {
		return err
	}
	k := stand.As(s.URL, made.GetSecret())
	if _, err := k.Runs.ListRuns(ctx, &v1.ListRunsRequest{ProjectId: mine.project}); err != nil {
		return fmt.Errorf("own project: %w", err)
	}
	for what, call := range map[string]struct {
		want connect.Code
		do   func() error
	}{
		"read another project": {connect.CodeNotFound, func() error {
			_, err := k.Runs.ListRuns(ctx, &v1.ListRunsRequest{ProjectId: other.project})
			return err
		}},
		"start a run": {connect.CodePermissionDenied, func() error {
			_, err := k.Runs.StartRun(ctx, &v1.StartRunRequest{ScenarioId: mine.scenario, Pool: s.Pool})
			return err
		}},
		"create a key": {connect.CodePermissionDenied, func() error { _, err := k.Keys.CreateKey(ctx, &v1.CreateKeyRequest{Name: "x"}); return err }},
	} {
		if err := call.do(); connect.CodeOf(err) != call.want {
			return fmt.Errorf("%s: %v, want %v", what, err, call.want)
		}
	}
	for _, method := range []string{"AuthService/VerifyKey", "ScenarioService/ResolveScenario", "HistoryService/AppendEvents", "RunService/WatchFinished", "NoService/Nothing"} {
		resp, err := http.Post(s.URL+"/canaryguard.v1."+method, "application/json", strings.NewReader("{}"))
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("internal method %s answered %d from outside", method, resp.StatusCode)
		}
	}
	// Отозванный ключ перестаёт работать не позже чем через минуту.
	if _, err := s.Keys.RevokeKey(ctx, &v1.RevokeKeyRequest{Id: made.GetKey().GetId()}); err != nil {
		return err
	}
	return eventually(ctx, "revoked key stopped working", func() (bool, error) {
		_, err := k.Runs.ListRuns(ctx, &v1.ListRunsRequest{ProjectId: mine.project})
		return connect.CodeOf(err) == connect.CodeUnauthenticated, nil
	})
}

func deletedProject(ctx context.Context, s *suite) error {
	sc, err := s.scene(ctx, "Deleted", spec{image: "canary-http", schedule: everyMinute})
	if err != nil {
		return err
	}
	if _, err := s.Projects.DeleteProject(ctx, &v1.DeleteProjectRequest{Id: sc.project}); err != nil {
		return err
	}
	return eventually(ctx, "schedule is off and says why", func() (bool, error) {
		list, err := s.Schedules.ListSchedules(ctx, &v1.ListSchedulesRequest{ProjectId: sc.project})
		if err != nil || len(list.GetSchedules()) != 1 {
			return false, err
		}
		p := list.GetSchedules()[0]
		return !p.GetEnabled() && p.GetDisabledReason() == "scenario was deleted", nil
	})
}

func (s *suite) faults(ctx context.Context, set map[string]string) error {
	body, _ := json.Marshal(set)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.ShopURL+"/admin/faults", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return expect(resp.StatusCode == http.StatusOK, "shop faults: %s", resp.Status)
}

func (s *suite) repair(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.faults(ctx, map[string]string{})
}

func alerts(ctx context.Context, s *suite) (err error) {
	if err := s.faults(ctx, map[string]string{"payments": "502"}); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.repair(ctx)) }()
	sc, err := s.scene(ctx, "Alerts", spec{image: "canary-http", env: shopEnv(nil), schedule: everyMinute})
	if err != nil {
		return err
	}
	defer sc.close(ctx)
	if _, err := s.Channels.CreateChannel(ctx, &v1.CreateChannelRequest{ProjectId: sc.project, Name: "hook", FailureThreshold: 2, Target: &v1.Target{
		Kind: &v1.Target_Webhook{Webhook: &v1.Webhook{Url: "http://tools:" + hookPort + "/hook", SigningKey: "key"}},
	}}); err != nil {
		return err
	}
	if err := eventually(ctx, "an alert about the failure", func() (bool, error) {
		return s.hooks.count(sc.project, `"event":"failure"`, "Pay: payment service answered 502", `"failures_in_a_row":2`) == 1, nil
	}); err != nil {
		return err
	}
	runs, err := sc.runs(ctx)
	if err != nil {
		return err
	}
	steps, err := s.History.ListSteps(ctx, &v1.ListStepsRequest{RunId: runs[len(runs)-1].GetId()})
	if err != nil {
		return err
	}
	list := steps.GetSteps()
	if len(list) != 6 || list[5].GetName() != "Pay" || list[5].GetStatus() != v1.StepStatus_STEP_STATUS_FAILED {
		return fmt.Errorf("steps %v", list)
	}
	if err := s.repair(ctx); err != nil {
		return err
	}
	if err := eventually(ctx, "a message about the recovery", func() (bool, error) { return s.hooks.count(sc.project, `"event":"recovery"`) == 1, nil }); err != nil {
		return err
	}
	return expect(s.hooks.count(sc.project) == 2, "%d messages, want 2", s.hooks.count(sc.project))
}

func deadShop(ctx context.Context, s *suite) (err error) {
	if err := s.faults(ctx, map[string]string{"all": "down"}); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.repair(ctx)) }()
	sc, err := s.scene(ctx, "Dead shop", spec{image: "canary-http", env: shopEnv(nil)})
	if err != nil {
		return err
	}
	run, err := sc.start(ctx)
	if err != nil {
		return err
	}
	got, err := s.status(ctx, run, passed, failed, timedOut, broken, lost)
	return errors.Join(err, expect(got.GetStatus() == failed && strings.HasPrefix(got.GetReason(), "Open home page: "), "%v (%s)", got.GetStatus(), got.GetReason()))
}

func (s *suite) outage(ctx context.Context, length time.Duration) (*record, *scene, error) {
	sc, err := s.scene(ctx, "Outage", spec{image: "canary-http", env: shopEnv(map[string]string{"STEP_DELAY": "7"}), timeout: 3 * time.Minute})
	if err != nil {
		return nil, nil, err
	}
	run, err := sc.start(ctx)
	if err != nil {
		return nil, nil, err
	}
	r := follow(ctx, s.Client, run, 0)
	if err := eventually(ctx, "the first step passed", func() (bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.passed) >= 1, nil
	}); err != nil {
		return r, sc, err
	}
	if r.final() != nil {
		return r, sc, errors.New("the run finished before the outage")
	}
	plug, err := s.machine.unplug(ctx)
	if err != nil {
		return r, sc, err
	}
	_ = backoff.Sleep(ctx, length)
	r.mu.Lock()
	seen := len(r.passed)
	r.mu.Unlock()
	return r, sc, errors.Join(plug(), expect(seen < 7, "events came while the agent was unplugged"))
}

func shortOutage(ctx context.Context, s *suite) error {
	r, sc, err := s.outage(ctx, 30*time.Second)
	if err != nil {
		return err
	}
	if err := eventually(ctx, "the result and the file came", func() (bool, error) { return r.final() != nil && len(r.files) == 1, nil }); err != nil {
		return err
	}
	runs, err := sc.runs(ctx)
	return errors.Join(err, r.complete(),
		expect(len(runs) == 1, "%d runs, want 1", len(runs)),
		expect(slices.Equal(r.statuses(), []v1.RunStatus{passed}), "results %v, want only PASSED", r.statuses()),
		expect(len(r.passed) == 7, "%d steps", len(r.passed)))
}

func longOutage(ctx context.Context, s *suite) error {
	r, sc, err := s.outage(ctx, 100*time.Second)
	if err != nil {
		return err
	}
	// Та же «страница», без переподключения, сначала видела LOST.
	if first := r.final(); first.GetStatus() != lost {
		return fmt.Errorf("during the outage the run was %v, want LOST", first.GetStatus())
	}
	if err := eventually(ctx, "the real result came", func() (bool, error) { return r.final().GetStatus() == passed && len(r.files) == 1, nil }); err != nil {
		return err
	}
	runs, err := sc.runs(ctx)
	return errors.Join(err, r.complete(),
		expect(len(runs) == 1, "%d runs, want 1", len(runs)),
		expect(slices.Equal(r.statuses(), []v1.RunStatus{lost, passed}), "results %v", r.statuses()),
		expect(len(r.passed) == 7, "%d steps", len(r.passed)))
}

func killedAgent(ctx context.Context, s *suite) (err error) {
	sc, err := s.scene(ctx, "Killed", spec{image: "canary-http", env: shopEnv(map[string]string{"STEP_DELAY": "8"}), timeout: 4 * time.Minute})
	if err != nil {
		return err
	}
	run, err := sc.start(ctx)
	if err != nil {
		return err
	}
	if _, err := s.status(ctx, run, running); err != nil {
		return err
	}
	_ = backoff.Sleep(ctx, 3*time.Second)
	if err := s.machine.kill(ctx, "agent"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.machine.start(ctx, "agent")) }()
	began := time.Now()
	got, err := s.status(ctx, run, lost)
	if err != nil {
		return err
	}
	if took := time.Since(began); took > 80*time.Second || got.GetReason() != "agent stopped responding" {
		return fmt.Errorf("LOST after %v (%s)", took, got.GetReason())
	}
	if err := s.machine.start(ctx, "agent"); err != nil {
		return err
	}
	got, err = s.status(ctx, run, broken)
	if err != nil {
		return err
	}
	if got.GetReason() != "agent was restarted" {
		return fmt.Errorf("reason %q", got.GetReason())
	}
	next, err := sc.start(ctx)
	if err != nil {
		return err
	}
	_, err = s.status(ctx, next, passed)
	return err
}

func storageOutage(ctx context.Context, s *suite) (err error) {
	sc, err := s.scene(ctx, "Storage", spec{image: "canary-http", env: shopEnv(nil)})
	if err != nil {
		return err
	}
	// Своя канарейка без контейнера: шлёт по сотне событий в секунду всё время,
	// пока history лежит.
	signer, err := auth.NewSigner(s.PrivateKey)
	if err != nil {
		return err
	}
	run := id.New()
	token, err := signer.Sign(auth.ForRun(run, sc.project, sc.scenario), time.Hour)
	if err != nil {
		return err
	}
	canary := stand.As(s.URL, token)
	sent := 0
	push := func(length time.Duration) error {
		for end := time.Now().Add(length); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			var batch []*v1.Event
			for range 20 {
				sent++
				batch = append(batch, &v1.Event{Id: fmt.Sprint("x-", sent), Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: fmt.Sprint("line ", sent)}}})
			}
			if _, err := canary.Telemetry.Ingest(ctx, &v1.IngestRequest{Events: batch}); err != nil {
				return fmt.Errorf("ingest while history is down: %w", err)
			}
		}
		return nil
	}
	if err := push(5 * time.Second); err != nil {
		return err
	}
	if err := s.machine.stop(ctx, "history"); err != nil {
		return err
	}
	err = push(time.Minute)
	if err := errors.Join(err, s.machine.start(ctx, "history")); err != nil {
		return err
	}
	r := follow(ctx, s.Client, run, 0)
	if err := eventually(ctx, fmt.Sprintf("all %d events are in history", sent), func() (bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.ids) >= sent, nil
	}); err != nil {
		return fmt.Errorf("%w, %d arrived", err, len(r.ids))
	}
	if err := r.complete(); err != nil {
		return err
	}

	if err := s.machine.stop(ctx, "s3"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.machine.start(ctx, "s3")) }()
	withFile, err := sc.start(ctx)
	if err != nil {
		return err
	}
	if _, err := s.status(ctx, withFile, passed); err != nil {
		return fmt.Errorf("run while S3 is down: %w", err)
	}
	_ = backoff.Sleep(ctx, 20*time.Second)
	if err := s.machine.start(ctx, "s3"); err != nil {
		return err
	}
	return eventually(ctx, "the file arrived after S3 came back", func() (bool, error) {
		text, err := s.download(ctx, withFile, "receipt.json")
		return strings.Contains(text, `"status": "paid"`), err
	})
}

func availability(ctx context.Context, s *suite) error {
	projects, err := s.Projects.ListProjects(ctx, &v1.ListProjectsRequest{})
	if err != nil {
		return err
	}
	day := durationpb.New(24 * time.Hour)
	checked := 0
	for _, p := range projects.GetProjects() {
		list, err := s.Runs.ListRuns(ctx, &v1.ListRunsRequest{ProjectId: p.GetId(), PageSize: 200})
		if err != nil {
			return err
		}
		counted := map[string]map[v1.RunStatus]int32{}
		for _, r := range list.GetRuns() {
			if counted[r.GetScenarioId()] == nil {
				counted[r.GetScenarioId()] = map[v1.RunStatus]int32{}
			}
			counted[r.GetScenarioId()][r.GetStatus()]++
		}
		overview, err := s.History.GetOverview(ctx, &v1.GetOverviewRequest{ProjectId: p.GetId(), Window: day})
		if err != nil {
			return err
		}
		for scenario, n := range counted {
			sla, err := s.History.GetSla(ctx, &v1.GetSlaRequest{ScenarioId: scenario, Window: day})
			if err != nil {
				return err
			}
			t := sla.GetTotal()
			if t.GetPassed() != n[passed] || t.GetFailed() != n[failed] || t.GetTimedOut() != n[timedOut] || t.GetExcluded() != n[broken]+n[lost]+n[skipped] {
				return fmt.Errorf("%s: history says %v, the list says %v", p.GetName(), t, n)
			}
			all := n[passed] + n[failed] + n[timedOut]
			if all > 0 && math.Abs(sla.GetRatio()-float64(n[passed])/float64(all)) > 1e-9 {
				return fmt.Errorf("%s: ratio %v of %v", p.GetName(), sla.GetRatio(), n)
			}
			for _, h := range overview.GetScenarios() {
				if h.GetScenarioId() == scenario && h.GetTally().GetPassed() != t.GetPassed() {
					return fmt.Errorf("%s: overview says %v, sla says %v", p.GetName(), h.GetTally(), t)
				}
			}
			checked++
		}
	}
	return expect(checked > 0, "there were no runs to count")
}
