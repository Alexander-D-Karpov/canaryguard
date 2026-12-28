package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/finished"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg/pgtest"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.akarpov.ru/canaryguard/history/internal/api"
	"go.akarpov.ru/canaryguard/history/internal/event"
	"go.akarpov.ru/canaryguard/history/internal/live"
	"go.akarpov.ru/canaryguard/history/internal/result"
	"go.akarpov.ru/canaryguard/history/internal/stats"
	"go.akarpov.ru/canaryguard/history/migrations"
)

type fixture struct {
	*rpctest.Server
	db      *pgxpool.Pool
	results *result.Store
	events  *event.Store
	handler *api.Server

	position int64
}

func start(t *testing.T, timing api.Timing) *fixture {
	t.Helper()
	db := pgtest.New(t, migrations.FS)
	hub := live.NewHub()
	f := &fixture{db: db, results: result.NewStore(db, hub), events: event.NewStore(db, hub)}
	f.handler = &api.Server{Events: f.events, Results: f.results, Stats: stats.NewStore(db), Hub: hub, Timing: timing}
	f.Server = rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterHistoryServiceHandler(s, f.handler)
	}, rpctest.WithMount(append(rpc.WebSocket(), connecthttp.WithReadMaxBytes(16<<20))...))
	return f
}

func (f *fixture) user() canaryguardv1connect.HistoryServiceClient {
	return canaryguardv1connect.NewHistoryServiceClient(f.As(rpctest.User))
}

type ids struct{ run, project, scenario string }

func newIDs() ids { return ids{id.New(), id.New(), id.New()} }

func logs(prefix string, from, n int) []*v1.Event {
	out := make([]*v1.Event, n)
	for i := range out {
		out[i] = &v1.Event{Id: fmt.Sprint(prefix, from+i), Time: timestamppb.Now(), Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: fmt.Sprint(prefix, from+i)}}}
	}
	return out
}

func stepStart(name string, at time.Time) *v1.Event {
	return &v1.Event{Id: "start-" + name, Time: timestamppb.New(at), Kind: &v1.Event_StepStart{StepStart: &v1.StepStart{Step: name, Milestone: "M"}}}
}

func stepPass(name string, at time.Time, ms int32) *v1.Event {
	return &v1.Event{Id: "pass-" + name, Time: timestamppb.New(at), Kind: &v1.Event_StepPass{StepPass: &v1.StepPass{Step: name, Milestone: "M", DurationMs: ms}}}
}

func (f *fixture) append(t *testing.T, r ids, events ...*v1.Event) {
	t.Helper()
	_, err := canaryguardv1connect.NewHistoryServiceClient(f.Service()).AppendEvents(t.Context(), &v1.AppendEventsRequest{
		Batches: []*v1.RunEvents{{RunId: r.run, ProjectId: r.project, ScenarioId: r.scenario, Events: events}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) finish(t *testing.T, r ids, status v1.RunStatus, revision int32, started time.Time, took time.Duration, reason string) {
	t.Helper()
	f.position++
	run := &v1.Run{
		Id: r.run, ProjectId: r.project, ScenarioId: r.scenario, Status: status, Revision: revision, Reason: reason, FinishedAt: timestamppb.New(started.Add(took)),
	}
	if status != v1.RunStatus_RUN_STATUS_SKIPPED {
		run.StartedAt = timestamppb.New(started)
	}
	if err := f.results.Apply(t.Context(), f.position, run); err != nil {
		t.Fatal(err)
	}
}

type watcher struct {
	events chan *v1.StoredEvent
	result chan *v1.Run
	done   chan error
	leave  context.CancelFunc
}

func (f *fixture) watch(t *testing.T, who auth.Principal, run string, after int64) *watcher {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	w := &watcher{make(chan *v1.StoredEvent, 10000), make(chan *v1.Run, 100), make(chan error, 1), cancel}
	t.Cleanup(cancel)
	client := canaryguardv1connect.NewHistoryServiceClient(rpc.External(http.DefaultClient, f.URL, f.Token(who), connecthttp.WithWebSocket()))
	stream, err := client.WatchRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&v1.WatchRunRequest{RunId: run, After: after}); err != nil {
		t.Fatal(err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			msg, err := stream.Receive()
			if err != nil {
				w.done <- err
				return
			}
			if e := msg.GetEvent(); e != nil {
				w.events <- e
			} else {
				w.result <- msg.GetFinished()
			}
		}
	}()
	return w
}

func (w *watcher) next(t *testing.T, n int) []*v1.StoredEvent {
	t.Helper()
	var out []*v1.StoredEvent
	deadline := time.After(20 * time.Second)
	for len(out) < n {
		select {
		case e := <-w.events:
			out = append(out, e)
		case <-deadline:
			t.Fatalf("got %d events, want %d", len(out), n)
		}
	}
	return out
}

func (w *watcher) wantResult(t *testing.T, status v1.RunStatus) {
	t.Helper()
	select {
	case r := <-w.result:
		if r.GetStatus() != status {
			t.Fatalf("result %v, want %v", r.GetStatus(), status)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no result, want %v", status)
	}
}

func count(t *testing.T, db *pgxpool.Pool, table string) (n int) {
	t.Helper()
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRepeatedBatchChangesNothing(t *testing.T) {
	f := start(t, api.DefaultTiming)
	r := newIDs()
	now := time.Now().Truncate(time.Millisecond)
	batch := append(logs("l", 0, 3), stepStart("Pay", now), stepPass("Pay", now.Add(time.Second), 900))
	batch = append(batch, batch[0]) // повтор внутри самой пачки
	var first []*v1.StoredEvent
	for i := range 3 {
		f.append(t, r, batch...)
		w := f.watch(t, rpctest.User, r.run, 0)
		got := w.next(t, 5)
		w.leave()
		if i == 0 {
			first = got
		}
		for j := range got {
			if got[j].GetPosition() != first[j].GetPosition() {
				t.Fatalf("repeat %d moved event %d", i, j)
			}
		}
	}
	if n := count(t, f.db, "events"); n != 5 {
		t.Fatalf("%d events", n)
	}
	resp, err := f.user().ListSteps(t.Context(), &v1.ListStepsRequest{RunId: r.run})
	if err != nil || len(resp.GetSteps()) != 1 {
		t.Fatalf("%v, %v", resp, err)
	}
	if s := resp.GetSteps()[0]; s.GetStatus() != v1.StepStatus_STEP_STATUS_PASSED || s.GetDurationMs() != 900 || !s.GetStartedAt().AsTime().Equal(now) || s.GetMilestone() != "M" {
		t.Fatalf("step %v", s)
	}
}

// Два писателя пишут одновременно, читатель рвёт связь и подключается снова.
// Каждое событие приходит один раз, внутри запуска по порядку.
func TestWatchRunHasNoGapsOrRepeats(t *testing.T) {
	f := start(t, api.DefaultTiming)
	mine, other := newIDs(), newIDs()
	const batches, size = 40, 10
	var wg sync.WaitGroup
	for _, r := range []ids{mine, other} {
		wg.Go(func() {
			for i := range batches {
				f.append(t, r, logs("l", i*size, size)...)
			}
		})
	}
	var got []string
	var after int64
	for len(got) < batches*size {
		w := f.watch(t, rpctest.User, mine.run, after)
		for _, e := range w.next(t, min(37, batches*size-len(got))) {
			if e.GetPosition() <= after {
				t.Fatalf("position %d after %d", e.GetPosition(), after)
			}
			after = e.GetPosition()
			got = append(got, e.GetEvent().GetId())
		}
		w.leave()
	}
	wg.Wait()
	for i, e := range got {
		if e != fmt.Sprint("l", i) {
			t.Fatalf("event %d is %s", i, e)
		}
	}
}

// Итог пришёл раньше событий: связь с узлом пропадала. Открытая страница
// получает опоздавшее и новый итог без переподключения.
func TestLateEventsAndCorrectedResult(t *testing.T) {
	f := start(t, api.DefaultTiming)
	r := newIDs()
	now := time.Now().Truncate(time.Millisecond)
	f.append(t, r, stepStart("Pay", now))
	w := f.watch(t, rpctest.User, r.run, 0)
	w.next(t, 1)
	f.finish(t, r, v1.RunStatus_RUN_STATUS_LOST, 3, now, 10*time.Second, "agent stopped responding")
	w.wantResult(t, v1.RunStatus_RUN_STATUS_LOST)

	step := func() *v1.Step {
		t.Helper()
		resp, err := f.user().ListSteps(t.Context(), &v1.ListStepsRequest{RunId: r.run})
		if err != nil || len(resp.GetSteps()) != 1 {
			t.Fatalf("%v, %v", resp, err)
		}
		return resp.GetSteps()[0]
	}
	if s := step(); s.GetStatus() != v1.StepStatus_STEP_STATUS_FAILED || s.GetError() != "agent stopped responding" || s.GetDurationMs() != 10000 {
		t.Fatalf("stuck step %v", s)
	}

	f.append(t, r, stepPass("Pay", now.Add(2*time.Second), 2000), logs("late", 0, 1)[0])
	w.next(t, 2)
	f.finish(t, r, v1.RunStatus_RUN_STATUS_PASSED, 4, now, 3*time.Second, "")
	w.wantResult(t, v1.RunStatus_RUN_STATUS_PASSED)
	if s := step(); s.GetStatus() != v1.StepStatus_STEP_STATUS_PASSED || s.GetError() != "" || s.GetDurationMs() != 2000 {
		t.Fatalf("step after the correction %v", s)
	}
	// Опоздавшая старая версия итога новую не затирает.
	f.finish(t, r, v1.RunStatus_RUN_STATUS_LOST, 3, now, 10*time.Second, "old")
	if got, err := f.results.Get(t.Context(), r.run); err != nil || got.GetStatus() != v1.RunStatus_RUN_STATUS_PASSED {
		t.Fatalf("%v, %v", got, err)
	}
}

func TestStreamClosesWhenQuiet(t *testing.T) {
	f := start(t, api.Timing{Quiet: 300 * time.Millisecond, Rotate: time.Minute})
	r := newIDs()
	f.append(t, r, logs("l", 0, 1)...)
	w := f.watch(t, rpctest.User, r.run, 0)
	w.next(t, 1)
	select {
	case err := <-w.done:
		t.Fatalf("stream of a running run was closed: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	f.finish(t, r, v1.RunStatus_RUN_STATUS_PASSED, 3, time.Now(), 0, "")
	w.wantResult(t, v1.RunStatus_RUN_STATUS_PASSED)
	select {
	case err := <-w.done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("closed with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream is still open")
	}
	w = f.watch(t, rpctest.User, id.New(), 0)
	rpctest.WantCode(t, <-w.done, connect.CodeNotFound)
}

func TestOtherProjectIsNotFound(t *testing.T) {
	f := start(t, api.DefaultTiming)
	r := newIDs()
	now := time.Now()
	f.append(t, r, stepPass("Pay", now, 5))
	f.finish(t, r, v1.RunStatus_RUN_STATUS_PASSED, 3, now, time.Second, "")
	stranger := rpctest.Key("k", []string{id.New()}, auth.RunsRead)
	c := canaryguardv1connect.NewHistoryServiceClient(f.As(stranger))
	day := durationpb.New(24 * time.Hour)
	for name, call := range map[string]func() error{
		"steps": func() error { _, err := c.ListSteps(t.Context(), &v1.ListStepsRequest{RunId: r.run}); return err },
		"logs":  func() error { _, err := c.ListLogs(t.Context(), &v1.ListLogsRequest{RunId: r.run}); return err },
		"files": func() error { _, err := c.ListFiles(t.Context(), &v1.ListFilesRequest{RunId: r.run}); return err },
		"sla": func() error {
			_, err := c.GetSla(t.Context(), &v1.GetSlaRequest{ScenarioId: r.scenario, Window: day})
			return err
		},
		"step stats": func() error {
			_, err := c.GetStepStats(t.Context(), &v1.GetStepStatsRequest{ScenarioId: r.scenario, Window: day})
			return err
		},
		"overview": func() error {
			_, err := c.GetOverview(t.Context(), &v1.GetOverviewRequest{ProjectId: r.project, Window: day})
			return err
		},
		"live": func() error { return <-f.watch(t, stranger, r.run, 0).done },
	} {
		if err := call(); connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("%s: %v, want not found", name, err)
		}
	}
	_, err := f.user().AppendEvents(t.Context(), &v1.AppendEventsRequest{})
	rpctest.WantCode(t, err, connect.CodePermissionDenied)
}

func TestLogsAndFiles(t *testing.T) {
	f := start(t, api.DefaultTiming)
	r := newIDs()
	f.append(t, r, logs("l", 0, 7)...)
	f.append(t, r, &v1.Event{Id: "file-1", Time: timestamppb.Now(), Kind: &v1.Event_FileAttached{FileAttached: &v1.FileAttached{
		FileId: "f1", Name: "pay.png", ContentType: "image/png", Size: 10, Step: "Pay", Milestone: "Payment"}}})
	var got []string
	var after int64
	for {
		resp, err := f.user().ListLogs(t.Context(), &v1.ListLogsRequest{RunId: r.run, After: after, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range resp.GetLines() {
			got, after = append(got, l.GetText()), l.GetPosition()
		}
		if !resp.GetHasMore() {
			break
		}
	}
	if !slices.Equal(got, []string{"l0", "l1", "l2", "l3", "l4", "l5", "l6"}) {
		t.Fatalf("logs %q", got)
	}
	files, err := f.user().ListFiles(t.Context(), &v1.ListFilesRequest{RunId: r.run})
	if err != nil || len(files.GetFiles()) != 1 {
		t.Fatalf("%v, %v", files, err)
	}
	if file := files.GetFiles()[0]; file.GetUrl() != "/files/"+r.project+"/"+r.run+"/f1" || file.GetMilestone() != "Payment" {
		t.Fatalf("file %v", file)
	}
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01 {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestStatsMatchHandCount(t *testing.T) {
	f := start(t, api.DefaultTiming)
	scenario, project := id.New(), id.New()
	now := time.Now().Truncate(time.Millisecond)
	add := func(ago time.Duration, status v1.RunStatus, took time.Duration, pay int32) {
		t.Helper()
		r := ids{id.New(), project, scenario}
		started := now.Add(-ago)
		if pay != 0 {
			f.append(t, r, stepStart("Open", started), stepPass("Open", started.Add(100*time.Millisecond), 100), stepStart("Pay", started.Add(100*time.Millisecond)))
		}
		if pay > 0 {
			f.append(t, r, stepPass("Pay", started.Add(took), pay))
		}
		f.finish(t, r, status, 3, started, took, "why")
	}
	const h = time.Hour
	// Успешные запуски 1, 2, 3 и 4 секунды: p50 = 2.5, p95 = 3.85, p99 = 3.97.
	for i := range int32(4) {
		add(time.Duration(i+1)*h, v1.RunStatus_RUN_STATUS_PASSED, time.Duration(i+1)*time.Second, (i+1)*100)
	}
	add(2*h, v1.RunStatus_RUN_STATUS_FAILED, 10*time.Second, -1)
	add(3*h, v1.RunStatus_RUN_STATUS_TIMED_OUT, 60*time.Second, -1)
	add(4*h, v1.RunStatus_RUN_STATUS_LOST, 60*time.Second, -1)
	add(5*h, v1.RunStatus_RUN_STATUS_ERROR, 0, 0)
	add(6*h, v1.RunStatus_RUN_STATUS_SKIPPED, 0, 0)
	add(25*h, v1.RunStatus_RUN_STATUS_FAILED, time.Second, -1) // за окном

	day := durationpb.New(24 * h)
	sla, err := f.user().GetSla(t.Context(), &v1.GetSlaRequest{ScenarioId: scenario, Window: day})
	if err != nil {
		t.Fatal(err)
	}
	if got := sla.GetTotal(); got.GetPassed() != 4 || got.GetFailed() != 1 || got.GetTimedOut() != 1 || got.GetExcluded() != 3 {
		t.Errorf("tally %v", got)
	}
	near(t, "ratio", sla.GetRatio(), 4.0/6)
	if len(sla.GetBuckets()) != 48 {
		t.Fatalf("%d buckets", len(sla.GetBuckets()))
	}
	var passed int32
	for _, b := range sla.GetBuckets() {
		passed += b.GetTally().GetPassed()
	}
	if passed != 4 {
		t.Errorf("buckets hold %d passed runs", passed)
	}

	st, err := f.user().GetStepStats(t.Context(), &v1.GetStepStatsRequest{ScenarioId: scenario, Window: day})
	if err != nil {
		t.Fatal(err)
	}
	near(t, "run p50", st.GetRun().GetLatency().GetP50Ms(), 2500)
	near(t, "run p95", st.GetRun().GetLatency().GetP95Ms(), 3850)
	near(t, "run p99", st.GetRun().GetLatency().GetP99Ms(), 3970)
	if len(st.GetSteps()) != 2 || st.GetSteps()[0].GetStep() != "Open" || st.GetSteps()[1].GetStep() != "Pay" {
		t.Fatalf("steps %v", st.GetSteps())
	}
	open, pay := st.GetSteps()[0], st.GetSteps()[1]
	// Потерянный запуск не учитывается вместе со своими шагами.
	if open.GetPassed() != 6 || open.GetFailed() != 0 || pay.GetPassed() != 4 || pay.GetFailed() != 2 {
		t.Errorf("open %d/%d, pay %d/%d", open.GetPassed(), open.GetFailed(), pay.GetPassed(), pay.GetFailed())
	}
	near(t, "pay p50", pay.GetLatency().GetP50Ms(), 250)
	if len(pay.GetBuckets()) != 48 {
		t.Fatalf("%d step buckets", len(pay.GetBuckets()))
	}
	filled := 0
	for _, b := range pay.GetBuckets() {
		if b.GetLatency() != nil {
			filled++
		}
	}
	if filled != 4 {
		t.Errorf("%d buckets with latency, want 4", filled)
	}

	ov, err := f.user().GetOverview(t.Context(), &v1.GetOverviewRequest{ProjectId: project, Window: day})
	if err != nil || len(ov.GetScenarios()) != 1 {
		t.Fatalf("%v, %v", ov, err)
	}
	sh := ov.GetScenarios()[0]
	near(t, "overview ratio", sh.GetRatio(), 4.0/6)
	near(t, "overview p95", sh.GetP95Ms(), 3850)
	if len(sh.GetRecent()) != 10 || sh.GetRecent()[0].GetStatus() != v1.RunStatus_RUN_STATUS_FAILED || sh.GetRecent()[9].GetStatus() != v1.RunStatus_RUN_STATUS_PASSED || sh.GetRecent()[0].GetReason() != "why" {
		t.Errorf("recent %v", sh.GetRecent())
	}
}

func TestEmptyAndWrongWindows(t *testing.T) {
	f := start(t, api.DefaultTiming)
	resp, err := f.user().GetSla(t.Context(), &v1.GetSlaRequest{ScenarioId: id.New(), Window: durationpb.New(7 * 24 * time.Hour)})
	if err != nil || resp.Ratio != nil || len(resp.GetBuckets()) != 48 {
		t.Fatalf("%v, %v", resp, err)
	}
	st, err := f.user().GetStepStats(t.Context(), &v1.GetStepStatsRequest{ScenarioId: id.New(), Window: durationpb.New(30 * 24 * time.Hour)})
	if err != nil || len(st.GetRun().GetBuckets()) != 48 || st.GetRun().GetLatency() != nil {
		t.Fatalf("%v, %v", st, err)
	}
	ov, err := f.user().GetOverview(t.Context(), &v1.GetOverviewRequest{ProjectId: id.New(), Window: durationpb.New(24 * time.Hour)})
	if err != nil || len(ov.GetScenarios()) != 0 {
		t.Fatalf("%v, %v", ov, err)
	}
	hour, err := f.user().GetStepStats(t.Context(), &v1.GetStepStatsRequest{ScenarioId: id.New(), Window: durationpb.New(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if b := hour.GetRun().GetBuckets(); b[1].GetStart().AsTime().Sub(b[0].GetStart().AsTime()) != 75*time.Second {
		t.Fatalf("buckets of an hour: %v", b[:2])
	}
	_, err = f.user().GetSla(t.Context(), &v1.GetSlaRequest{ScenarioId: id.New(), Window: durationpb.New(2 * time.Hour)})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}

func TestSeveralScenariosInOverview(t *testing.T) {
	f := start(t, api.DefaultTiming)
	project := id.New()
	want := map[string]int{}
	for i := range 5 {
		scenario := id.New()
		want[scenario] = 60 + i
		for j := range want[scenario] {
			f.finish(t, ids{id.New(), project, scenario}, v1.RunStatus_RUN_STATUS_PASSED, 3, time.Now().Add(-time.Duration(j)*time.Minute), time.Second, "")
		}
	}
	f.finish(t, newIDs(), v1.RunStatus_RUN_STATUS_PASSED, 3, time.Now(), time.Second, "")
	ov, err := f.user().GetOverview(t.Context(), &v1.GetOverviewRequest{ProjectId: project, Window: durationpb.New(24 * time.Hour)})
	if err != nil || len(ov.GetScenarios()) != 5 {
		t.Fatalf("%d scenarios, %v", len(ov.GetScenarios()), err)
	}
	for _, s := range ov.GetScenarios() {
		if int(s.GetTally().GetPassed()) != want[s.GetScenarioId()] || len(s.GetRecent()) != 60 {
			t.Errorf("scenario has %d passed and %d recent", s.GetTally().GetPassed(), len(s.GetRecent()))
		}
	}
}

// scheduler отдаёт три записи и рвёт связь после каждой.
type scheduler struct {
	canaryguardv1connect.UnimplementedRunServiceHandler
	runs []*v1.Run
}

func (s *scheduler) WatchFinished(_ context.Context, req *v1.WatchFinishedRequest, stream canaryguardv1connect.RunServiceWatchFinishedServerStream) error {
	i := int(req.GetAfter())
	if i >= len(s.runs) {
		return errors.New("nothing new")
	}
	if err := stream.Send(&v1.WatchFinishedResponse{Position: int64(i + 1), Run: s.runs[i]}); err != nil {
		return err
	}
	return errors.New("connection lost")
}

func TestFollowSurvivesDisconnects(t *testing.T) {
	f := start(t, api.DefaultTiming)
	sch := &scheduler{}
	for i := range int32(3) {
		r := newIDs()
		sch.runs = append(sch.runs, &v1.Run{Id: r.run, ProjectId: r.project, ScenarioId: r.scenario, Status: v1.RunStatus_RUN_STATUS_PASSED, Revision: i + 1, FinishedAt: timestamppb.Now()})
	}
	srv := rpctest.New(t, func(s *connect.Server) { canaryguardv1connect.RegisterRunServiceHandler(s, sch) })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = finished.Follow(ctx, srv.Service(), f.results) }()
	deadline := time.Now().Add(10 * time.Second)
	for count(t, f.db, "runs") < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if p, err := f.results.Position(t.Context()); err != nil || p != 3 || count(t, f.db, "runs") != 3 {
		t.Fatalf("position %d, %d runs, %v", p, count(t, f.db, "runs"), err)
	}
}

func TestCleaning(t *testing.T) {
	f := start(t, api.DefaultTiming)
	r := newIDs()
	f.append(t, r, append(logs("l", 0, 3), stepPass("Pay", time.Now(), 1))...)
	f.finish(t, r, v1.RunStatus_RUN_STATUS_PASSED, 3, time.Now(), 0, "")
	old := newIDs()
	old.run = "0189" + strings.TrimPrefix(old.run, old.run[:4]) // 2023 год
	f.append(t, old, stepPass("Pay", time.Now(), 1))
	f.finish(t, old, v1.RunStatus_RUN_STATUS_PASSED, 3, time.Now(), 0, "")
	if _, err := f.db.Exec(t.Context(), "UPDATE events SET created_at = now() - interval '15 days' WHERE event_id IN ('l0', 'l1')"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.events.Clean(t.Context()), f.results.Clean(t.Context())); err != nil {
		t.Fatal(err)
	}
	if e, s, n := count(t, f.db, "events"), count(t, f.db, "steps"), count(t, f.db, "runs"); e != 3 || s != 1 || n != 1 {
		t.Fatalf("left %d events, %d steps, %d runs", e, s, n)
	}
}
