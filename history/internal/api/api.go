package api

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/history/internal/event"
	"go.akarpov.ru/canaryguard/history/internal/live"
	"go.akarpov.ru/canaryguard/history/internal/result"
	"go.akarpov.ru/canaryguard/history/internal/stats"
)

const (
	defaultLogs = 500
	maxLogs     = 5000
	watchPage   = 500
)

type Timing struct {
	// Quiet: столько поток открыт после последней новости о завершённом запуске.
	Quiet time.Duration
	// Rotate: потом клиент подключается заново, и права проверяются ещё раз.
	Rotate time.Duration
}

var DefaultTiming = Timing{Quiet: 10 * time.Minute, Rotate: time.Hour}

type Server struct {
	Events  *event.Store
	Results *result.Store
	Stats   *stats.Store
	Hub     *live.Hub
	Timing  Timing
}

func (s *Server) AppendEvents(ctx context.Context, req *v1.AppendEventsRequest) (*v1.AppendEventsResponse, error) {
	if err := s.Events.Append(ctx, req.GetBatches()); err != nil {
		return nil, err
	}
	return &v1.AppendEventsResponse{}, nil
}

// WatchRun отдаёт прошлые события запуска и новые по мере записи. Прошлое и
// настоящее читаются одним и тем же запросом, склеивать нечего.
//
// Клиент шлёт один запрос и сразу закрывает свою сторону, поэтому второй раз
// читать из потока незачем: конец чтения не значит, что страницу закрыли. Об
// уходе клиента говорит отмена ctx.
func (s *Server) WatchRun(ctx context.Context, stream canaryguardv1connect.HistoryServiceWatchRunServerStream) error {
	req, err := stream.Receive()
	if err != nil {
		return err
	}
	run, err := id.Parse("run", req.GetRunId())
	if err != nil {
		return err
	}
	watcher := s.Hub.Watch(run)
	defer watcher.Close()

	opened, news := time.Now(), time.Now()
	after, revision, allowed := req.GetAfter(), int32(0), false
	for time.Since(opened) < s.Timing.Rotate {
		changed := watcher.Changed()
		if !allowed {
			// Запуск ещё ничего не прислал, и чей он, неизвестно. Ждём молча.
			if allowed, err = s.allowed(ctx, run); err != nil {
				return err
			}
			if !allowed && time.Since(opened) > s.Timing.Quiet {
				return fmt.Errorf("run %s: %w", run, errs.NotFound)
			}
		}
		more := false
		if allowed {
			sent, full, err := s.sendNews(ctx, stream, run, &after, &revision)
			if err != nil {
				return err
			}
			if sent {
				news = time.Now()
			}
			more = full
		}
		if more {
			continue
		}
		if revision > 0 && time.Since(news) > s.Timing.Quiet {
			return nil
		}
		if err := wake.Wait(ctx, changed, time.Second); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) sendNews(ctx context.Context, stream canaryguardv1connect.HistoryServiceWatchRunServerStream, run string, after *int64, revision *int32) (sent, full bool, err error) {
	// Итог читаем раньше событий, а отправляем позже: тогда вместе с ним уже ушло
	// всё, что было записано до него.
	r, err := s.Results.Get(ctx, run)
	if err != nil {
		return false, false, err
	}
	events, err := s.Events.After(ctx, run, *after, watchPage)
	if err != nil {
		return false, false, err
	}
	for _, e := range events {
		err := stream.Send(&v1.WatchRunResponse{Update: &v1.WatchRunResponse_Event{Event: &v1.StoredEvent{Position: e.Pos, Event: e.Event}}})
		if err != nil {
			return false, false, err
		}
		*after, sent = e.Pos, true
	}
	if r.GetRevision() > *revision {
		if err := stream.Send(&v1.WatchRunResponse{Update: &v1.WatchRunResponse_Finished{Finished: r}}); err != nil {
			return false, false, err
		}
		*revision, sent = r.GetRevision(), true
	}
	return sent, len(events) == watchPage, nil
}

// allowed проверяет доступ к запуску. false без ошибки значит, что о запуске
// пока ничего не известно.
func (s *Server) allowed(ctx context.Context, run string) (bool, error) {
	project, err := s.Results.ProjectOf(ctx, run)
	if err != nil || project == "" {
		return false, err
	}
	if auth.From(ctx).CheckProject(project) != nil {
		return false, fmt.Errorf("run %s: %w", run, errs.NotFound)
	}
	return true, nil
}

// ownRun разбирает id запуска и проверяет доступ. Запуск, о котором ничего не
// известно, выглядит как пустой: он мог только что начаться.
func (s *Server) ownRun(ctx context.Context, raw string) (string, error) {
	run, err := id.Parse("run", raw)
	if err != nil {
		return "", err
	}
	_, err = s.allowed(ctx, run)
	return run, err
}

func (s *Server) ListSteps(ctx context.Context, req *v1.ListStepsRequest) (*v1.ListStepsResponse, error) {
	run, err := s.ownRun(ctx, req.GetRunId())
	if err != nil {
		return nil, err
	}
	steps, err := s.Results.Steps(ctx, run)
	if err != nil {
		return nil, err
	}
	out := &v1.ListStepsResponse{Steps: make([]*v1.Step, len(steps))}
	for i, st := range steps {
		out.Steps[i] = &v1.Step{
			Milestone: st.Milestone, Name: st.Name, Status: v1.StepStatus(v1.StepStatus_value["STEP_STATUS_"+st.Status]),
			StartedAt: timestamppb.New(st.StartedAt), DurationMs: st.DurationMS, Error: st.Error,
		}
	}
	return out, nil
}

func (s *Server) ListLogs(ctx context.Context, req *v1.ListLogsRequest) (*v1.ListLogsResponse, error) {
	run, err := s.ownRun(ctx, req.GetRunId())
	if err != nil {
		return nil, err
	}
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = defaultLogs
	}
	limit = min(limit, maxLogs)
	lines, err := s.Events.Logs(ctx, run, req.GetAfter(), limit+1)
	if err != nil {
		return nil, err
	}
	out := &v1.ListLogsResponse{HasMore: len(lines) > limit}
	for _, e := range lines[:min(len(lines), limit)] {
		l := e.Event.GetLogChunk()
		out.Lines = append(out.Lines, &v1.LogLine{
			Position: e.Pos, Time: e.Event.GetTime(), Level: l.GetLevel(), Step: l.GetStep(), Milestone: l.GetMilestone(), Text: l.GetText(),
		})
	}
	return out, nil
}

func (s *Server) ListFiles(ctx context.Context, req *v1.ListFilesRequest) (*v1.ListFilesResponse, error) {
	run, err := s.ownRun(ctx, req.GetRunId())
	if err != nil {
		return nil, err
	}
	files, err := s.Events.Files(ctx, run)
	if err != nil {
		return nil, err
	}
	project, err := s.Results.ProjectOf(ctx, run)
	if err != nil {
		return nil, err
	}
	out := &v1.ListFilesResponse{}
	for _, e := range files {
		f := e.Event.GetFileAttached()
		out.Files = append(out.Files, &v1.File{
			Id: f.GetFileId(), Name: f.GetName(), ContentType: f.GetContentType(), Size: f.GetSize(), Step: f.GetStep(), Milestone: f.GetMilestone(),
			Url: "/files/" + project + "/" + run + "/" + f.GetFileId(),
		})
	}
	return out, nil
}

// ownScenario делает то же для сценария. У сценария без запусков показателей
// нет, и ответ пустой.
func (s *Server) ownScenario(ctx context.Context, raw string, window *durationpb.Duration) (string, stats.Window, error) {
	scenario, err := id.Parse("scenario", raw)
	if err != nil {
		return "", stats.Window{}, err
	}
	w, err := stats.NewWindow(window.AsDuration(), time.Now())
	if err != nil {
		return "", stats.Window{}, err
	}
	project, err := s.Stats.ProjectOf(ctx, scenario)
	if err != nil {
		return "", stats.Window{}, err
	}
	if project != "" && auth.From(ctx).CheckProject(project) != nil {
		return "", stats.Window{}, fmt.Errorf("scenario %s: %w", scenario, errs.NotFound)
	}
	return scenario, w, nil
}

func (s *Server) GetSla(ctx context.Context, req *v1.GetSlaRequest) (*v1.GetSlaResponse, error) {
	scenario, w, err := s.ownScenario(ctx, req.GetScenarioId(), req.GetWindow())
	if err != nil {
		return nil, err
	}
	sla, err := s.Stats.SLA(ctx, scenario, w)
	if err != nil {
		return nil, err
	}
	out := &v1.GetSlaResponse{Total: tallyToProto(sla.Total), Ratio: sla.Total.Ratio()}
	for i, t := range sla.Buckets {
		out.Buckets = append(out.Buckets, &v1.SlaBucket{Start: timestamppb.New(w.At(i)), Tally: tallyToProto(t)})
	}
	return out, nil
}

func (s *Server) GetStepStats(ctx context.Context, req *v1.GetStepStatsRequest) (*v1.GetStepStatsResponse, error) {
	scenario, w, err := s.ownScenario(ctx, req.GetScenarioId(), req.GetWindow())
	if err != nil {
		return nil, err
	}
	run, steps, err := s.Stats.Steps(ctx, scenario, w)
	if err != nil {
		return nil, err
	}
	out := &v1.GetStepStatsResponse{Run: seriesToProto(run, w)}
	for _, st := range steps {
		out.Steps = append(out.Steps, seriesToProto(st, w))
	}
	return out, nil
}

func (s *Server) GetOverview(ctx context.Context, req *v1.GetOverviewRequest) (*v1.GetOverviewResponse, error) {
	project, err := id.Parse("project", req.GetProjectId())
	if err != nil {
		return nil, err
	}
	if err := auth.From(ctx).CheckProject(project); err != nil {
		return nil, err
	}
	w, err := stats.NewWindow(req.GetWindow().AsDuration(), time.Now())
	if err != nil {
		return nil, err
	}
	health, err := s.Stats.Overview(ctx, project, w)
	if err != nil {
		return nil, err
	}
	out := &v1.GetOverviewResponse{}
	for _, h := range health {
		sh := &v1.ScenarioHealth{ScenarioId: h.Scenario, Tally: tallyToProto(h.Tally), Ratio: h.Tally.Ratio(), P95Ms: h.P95}
		for _, r := range h.Recent {
			sh.Recent = append(sh.Recent, &v1.RunPoint{
				RunId: r.ID, Status: result.StatusFromName(r.Status), DurationMs: r.DurationMS, FinishedAt: timestamppb.New(r.FinishedAt), Reason: r.Reason,
			})
		}
		out.Scenarios = append(out.Scenarios, sh)
	}
	return out, nil
}

func tallyToProto(t stats.Tally) *v1.Tally {
	return &v1.Tally{Passed: t.Passed, Failed: t.Failed, TimedOut: t.TimedOut, Excluded: t.Excluded}
}

func seriesToProto(s stats.Series, w stats.Window) *v1.StepStats {
	out := &v1.StepStats{
		Milestone: s.Milestone, Step: s.Step, Latency: latencyToProto(s.Total.Latency), Passed: s.Total.Passed, Failed: s.Total.Failed,
	}
	for i, p := range s.Buckets {
		out.Buckets = append(out.Buckets, &v1.StepBucket{
			Start: timestamppb.New(w.At(i)), Latency: latencyToProto(p.Latency), Passed: p.Passed, Failed: p.Failed,
		})
	}
	return out
}

func latencyToProto(l *stats.Latency) *v1.Percentiles {
	if l == nil {
		return nil
	}
	return &v1.Percentiles{P50Ms: l.P50, P95Ms: l.P95, P99Ms: l.P99}
}
