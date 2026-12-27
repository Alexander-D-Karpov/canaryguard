package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/valid"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/scheduler/internal/dispatch"
	"go.akarpov.ru/canaryguard/scheduler/internal/run"
	"go.akarpov.ru/canaryguard/scheduler/internal/schedule"
)

const (
	defaultPage = 50
	maxPage     = 200
	maxAgent    = 100
	maxRequest  = 100
	journalPage = 500
)

func projectID(ctx context.Context, raw string) (string, error) {
	p, err := id.Parse("project", raw)
	if err != nil {
		return "", err
	}
	return p, auth.From(ctx).CheckProject(p)
}

func optionalID(what, raw string) (*string, error) {
	if raw == "" {
		return nil, nil
	}
	parsed, err := id.Parse(what, raw)
	return &parsed, err
}

// ownScenario узнаёт у control проект сценария и проверяет доступ к нему.
func ownScenario(ctx context.Context, scenarios canaryguardv1connect.ScenarioServiceClient, raw string) (scenarioID, project string, err error) {
	scenarioID, err = id.Parse("scenario", raw)
	if err != nil {
		return "", "", err
	}
	resp, err := scenarios.GetScenario(ctx, &v1.GetScenarioRequest{Id: scenarioID})
	switch {
	case connect.CodeOf(err) == connect.CodeNotFound:
		return "", "", fmt.Errorf("scenario %s: %w", scenarioID, errs.NotFound)
	case err != nil:
		return "", "", fmt.Errorf("control does not answer, %v: %w", err, errs.Unavailable)
	}
	project = resp.GetScenario().GetProjectId()
	if auth.From(ctx).CheckProject(project) != nil {
		return "", "", fmt.Errorf("scenario %s: %w", scenarioID, errs.NotFound)
	}
	return scenarioID, project, nil
}

type Schedules struct {
	Store     *schedule.Store
	Scenarios canaryguardv1connect.ScenarioServiceClient
}

func (s *Schedules) CreateSchedule(ctx context.Context, req *v1.CreateScheduleRequest) (*v1.CreateScheduleResponse, error) {
	timing, err := schedule.ParseTiming(req.GetCron(), req.GetTimezone())
	if err != nil {
		return nil, err
	}
	scenarioID, project, err := ownScenario(ctx, s.Scenarios, req.GetScenarioId())
	if err != nil {
		return nil, err
	}
	sch, err := s.Store.Create(ctx, project, scenarioID, req.GetPool(), timing)
	if err != nil {
		return nil, err
	}
	return &v1.CreateScheduleResponse{Schedule: scheduleToProto(sch)}, nil
}

func (s *Schedules) ListSchedules(ctx context.Context, req *v1.ListSchedulesRequest) (*v1.ListSchedulesResponse, error) {
	pid, err := projectID(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	scenarioID, err := optionalID("scenario", req.GetScenarioId())
	if err != nil {
		return nil, err
	}
	list, err := s.Store.List(ctx, pid, scenarioID)
	if err != nil {
		return nil, err
	}
	out := &v1.ListSchedulesResponse{Schedules: make([]*v1.Schedule, len(list))}
	for i, sch := range list {
		out.Schedules[i] = scheduleToProto(sch)
	}
	return out, nil
}

func (s *Schedules) UpdateSchedule(ctx context.Context, req *v1.UpdateScheduleRequest) (*v1.UpdateScheduleResponse, error) {
	sch, err := s.load(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	timing, err := schedule.ParseTiming(req.GetCron(), req.GetTimezone())
	if err != nil {
		return nil, err
	}
	if sch, err = s.Store.Update(ctx, sch.ID, req.GetPool(), req.GetEnabled(), timing); err != nil {
		return nil, err
	}
	return &v1.UpdateScheduleResponse{Schedule: scheduleToProto(sch)}, nil
}

func (s *Schedules) DeleteSchedule(ctx context.Context, req *v1.DeleteScheduleRequest) (*v1.DeleteScheduleResponse, error) {
	sch, err := s.load(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if err := s.Store.Delete(ctx, sch.ID); err != nil {
		return nil, err
	}
	return &v1.DeleteScheduleResponse{}, nil
}

func (s *Schedules) PreviewSchedule(_ context.Context, req *v1.PreviewScheduleRequest) (*v1.PreviewScheduleResponse, error) {
	timing, err := schedule.ParseTiming(req.GetCron(), req.GetTimezone())
	if err != nil {
		return nil, err
	}
	out := &v1.PreviewScheduleResponse{}
	for _, at := range timing.Upcoming(time.Now(), 3) {
		out.NextRuns = append(out.NextRuns, timestamppb.New(at))
	}
	return out, nil
}

func (s *Schedules) load(ctx context.Context, raw string) (schedule.Schedule, error) {
	scheduleID, err := id.Parse("schedule", raw)
	if err != nil {
		return schedule.Schedule{}, err
	}
	sch, err := s.Store.Get(ctx, scheduleID)
	if err != nil {
		return schedule.Schedule{}, err
	}
	if auth.From(ctx).CheckProject(sch.ProjectID) != nil {
		return schedule.Schedule{}, fmt.Errorf("schedule: %w", errs.NotFound)
	}
	return sch, nil
}

func scheduleToProto(s schedule.Schedule) *v1.Schedule {
	return &v1.Schedule{
		Id: s.ID, ProjectId: s.ProjectID, ScenarioId: s.ScenarioID, Cron: s.Cron, Timezone: s.Timezone, Pool: s.Pool,
		Enabled: s.Enabled, DisabledReason: s.DisabledReason, NextRunAt: timestamppb.New(s.NextRunAt),
	}
}

type Runs struct {
	Store     *run.Store
	Scenarios canaryguardv1connect.ScenarioServiceClient
}

func (s *Runs) StartRun(ctx context.Context, req *v1.StartRunRequest) (*v1.StartRunResponse, error) {
	if err := valid.Pool(req.GetPool()); err != nil {
		return nil, err
	}
	if len(req.GetRequestId()) > maxRequest {
		return nil, fmt.Errorf("request_id must be at most %d characters: %w", maxRequest, errs.Invalid)
	}
	scenarioID, project, err := ownScenario(ctx, s.Scenarios, req.GetScenarioId())
	if err != nil {
		return nil, err
	}
	r, err := s.Store.Start(ctx, project, scenarioID, req.GetPool(), req.GetRequestId())
	if err != nil {
		return nil, err
	}
	return &v1.StartRunResponse{Run: r.ToProto()}, nil
}

func (s *Runs) GetRun(ctx context.Context, req *v1.GetRunRequest) (*v1.GetRunResponse, error) {
	runID, err := id.Parse("run", req.GetId())
	if err != nil {
		return nil, err
	}
	r, err := s.Store.Get(ctx, runID)
	if err != nil {
		return nil, err
	}
	if auth.From(ctx).CheckProject(r.ProjectID) != nil {
		return nil, fmt.Errorf("run: %w", errs.NotFound)
	}
	return &v1.GetRunResponse{Run: r.ToProto()}, nil
}

func (s *Runs) ListRuns(ctx context.Context, req *v1.ListRunsRequest) (*v1.ListRunsResponse, error) {
	f := run.Filter{Limit: defaultPage}
	var err error
	if f.ProjectID, err = projectID(ctx, req.GetProjectId()); err != nil {
		return nil, err
	}
	if f.ScenarioID, err = optionalID("scenario", req.GetScenarioId()); err != nil {
		return nil, err
	}
	if f.Before, err = optionalID("page", req.GetPageToken()); err != nil {
		return nil, fmt.Errorf("page_token is not valid: %w", errs.Invalid)
	}
	for _, p := range req.GetStatuses() {
		status, err := run.StatusFromProto(p)
		if err != nil {
			return nil, err
		}
		f.Statuses = append(f.Statuses, status)
	}
	if n := int(req.GetPageSize()); n > 0 {
		f.Limit = min(n, maxPage)
	}
	size := f.Limit
	f.Limit++ // лишняя запись показывает, что есть ещё страница
	list, err := s.Store.List(ctx, f)
	if err != nil {
		return nil, err
	}
	out := &v1.ListRunsResponse{}
	if len(list) > size {
		list = list[:size]
		out.NextPageToken = list[size-1].ID
	}
	for _, r := range list {
		out.Runs = append(out.Runs, r.ToProto())
	}
	return out, nil
}

// WatchFinished отдаёт журнал завершённых запусков, потом новые записи по мере
// появления.
func (s *Runs) WatchFinished(ctx context.Context, req *v1.WatchFinishedRequest, stream canaryguardv1connect.RunServiceWatchFinishedServerStream) error {
	after := req.GetAfter()
	for {
		changed := s.Store.Finished.Changed()
		records, err := s.Store.Journal(ctx, after, journalPage)
		if err != nil {
			return err
		}
		for _, rec := range records {
			r := new(v1.Run)
			if err := proto.Unmarshal(rec.Run, r); err != nil {
				return fmt.Errorf("journal record %d: %w", rec.Position, err)
			}
			if err := stream.Send(&v1.WatchFinishedResponse{Position: rec.Position, Run: r}); err != nil {
				return err
			}
			after = rec.Position
		}
		if len(records) == journalPage {
			continue
		}
		if err := wake.Wait(ctx, changed, time.Second); err != nil {
			return err
		}
	}
}

type Agents struct {
	Store      *run.Store
	Dispatcher *dispatch.Dispatcher
}

func (s *Agents) AcquireJob(ctx context.Context, req *v1.AcquireJobRequest) (*v1.AcquireJobResponse, error) {
	who, agent := auth.From(ctx), strings.TrimSpace(req.GetAgent())
	if agent == "" || len(agent) > maxAgent {
		return nil, fmt.Errorf("agent name must be 1 to %d characters: %w", maxAgent, errs.Invalid)
	}
	if err := valid.Pool(req.GetPool()); err != nil {
		return nil, err
	}
	if err := who.CheckPool(req.GetPool()); err != nil {
		return nil, err
	}
	job, err := s.Dispatcher.Acquire(ctx, who, agent, req.GetPool())
	if err != nil {
		return nil, err
	}
	return &v1.AcquireJobResponse{Job: job}, nil
}

func (s *Agents) RenewJob(ctx context.Context, req *v1.RenewJobRequest) (*v1.RenewJobResponse, error) {
	runID, err := id.Parse("run", req.GetRunId())
	if err != nil {
		return nil, err
	}
	until, err := s.Store.Renew(ctx, runID, auth.From(ctx).ID)
	if err != nil {
		return nil, err
	}
	return &v1.RenewJobResponse{LeaseUntil: timestamppb.New(until)}, nil
}

func (s *Agents) CompleteJob(ctx context.Context, req *v1.CompleteJobRequest) (*v1.CompleteJobResponse, error) {
	runID, err := id.Parse("run", req.GetRunId())
	if err != nil {
		return nil, err
	}
	err = s.Store.Complete(ctx, runID, auth.From(ctx).ID, run.Report{
		Outcome: req.GetOutcome(), ExitCode: req.GetExitCode(), Message: req.GetMessage(),
		StartedAt: req.GetStartedAt().AsTime(), FinishedAt: req.GetFinishedAt().AsTime(),
	})
	if err != nil {
		return nil, err
	}
	return &v1.CompleteJobResponse{}, nil
}

// ListAgents возвращает агентов. Узлы общие для всех проектов, поэтому ключу,
// ограниченному проектами, показываем только те пулы, которые ему выданы.
func (s *Agents) ListAgents(ctx context.Context, _ *v1.ListAgentsRequest) (*v1.ListAgentsResponse, error) {
	who := auth.From(ctx)
	if len(who.Projects) > 0 && len(who.Pools) == 0 {
		return &v1.ListAgentsResponse{}, nil
	}
	agents, err := s.Store.Agents(ctx, who.Pools)
	if err != nil {
		return nil, err
	}
	out := &v1.ListAgentsResponse{Agents: make([]*v1.Agent, len(agents))}
	for i, a := range agents {
		out.Agents[i] = &v1.Agent{Name: a.Name, Pool: a.Pool, LastSeenAt: timestamppb.New(a.LastSeenAt), Running: a.Running}
	}
	return out, nil
}
