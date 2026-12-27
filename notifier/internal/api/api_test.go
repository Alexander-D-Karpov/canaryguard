package api_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/pg/pgtest"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.akarpov.ru/canaryguard/common/seal"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/notifier/internal/alert"
	"go.akarpov.ru/canaryguard/notifier/internal/api"
	"go.akarpov.ru/canaryguard/notifier/internal/channel"
	"go.akarpov.ru/canaryguard/notifier/internal/delivery"
	"go.akarpov.ru/canaryguard/notifier/internal/send"
	"go.akarpov.ru/canaryguard/notifier/migrations"
)

type scenarios struct {
	canaryguardv1connect.UnimplementedScenarioServiceHandler
	down bool
}

func (s *scenarios) GetScenario(_ context.Context, req *v1.GetScenarioRequest) (*v1.GetScenarioResponse, error) {
	if s.down {
		return nil, fmt.Errorf("down: %w", errs.Unavailable)
	}
	return &v1.GetScenarioResponse{Scenario: &v1.Scenario{Id: req.GetId(), Name: "Checkout"}}, nil
}

type fixture struct {
	*rpctest.Server
	db        *pgxpool.Pool
	alerts    *alert.Store
	worker    *delivery.Worker
	scenarios *scenarios
	project   string
	position  int64

	mu     sync.Mutex
	status []int // ответы получателя по очереди, потом 200
	got    []string
	hook   string
}

func start(t *testing.T) *fixture {
	t.Helper()
	db := pgtest.New(t, migrations.FS)
	box, err := seal.New("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if err != nil {
		t.Fatal(err)
	}
	created := new(wake.Signal)
	f := &fixture{db: db, alerts: alert.NewStore(db, created), project: id.New(), scenarios: &scenarios{}}
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.got = append(f.got, r.Header.Get("Idempotency-Key")+" "+string(body))
		if len(f.status) > 0 {
			w.WriteHeader(f.status[0])
			f.status = f.status[1:]
		}
	}))
	t.Cleanup(receiver.Close)
	f.hook = receiver.URL
	sender := send.New("https://c", "", true)
	channels, deliveries := channel.NewStore(db, box), delivery.NewStore(db)
	f.Server = rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterChannelServiceHandler(s, &api.Server{Channels: channels, Deliveries: deliveries, Send: sender.Send})
		canaryguardv1connect.RegisterScenarioServiceHandler(s, f.scenarios)
	})
	f.worker = &delivery.Worker{
		Store: deliveries, Channels: channels, Scenarios: canaryguardv1connect.NewScenarioServiceClient(f.Service()), Send: sender.Send, Created: created,
		Pauses: []time.Duration{50 * time.Millisecond, 50 * time.Millisecond}, Parallel: 4,
	}
	return f
}

func (f *fixture) run(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = f.worker.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (f *fixture) client() canaryguardv1connect.ChannelServiceClient {
	return canaryguardv1connect.NewChannelServiceClient(f.As(rpctest.User))
}

func (f *fixture) channel(t *testing.T, name string, threshold int32) *v1.Channel {
	t.Helper()
	resp, err := f.client().CreateChannel(t.Context(), &v1.CreateChannelRequest{
		ProjectId: f.project, Name: name, FailureThreshold: threshold,
		Target: &v1.Target{Kind: &v1.Target_Webhook{Webhook: &v1.Webhook{Url: f.hook, SigningKey: "key"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetChannel()
}

type schedule struct {
	f        *fixture
	id, scen string
	n        int
}

func (f *fixture) schedule() *schedule { return &schedule{f: f, id: id.New(), scen: id.New()} }

func (s *schedule) make(status v1.RunStatus) *v1.Run {
	s.n++
	at := time.Now().Add(time.Duration(s.n) * time.Minute)
	return &v1.Run{
		Id: id.New(), ProjectId: s.f.project, ScenarioId: s.scen, ScheduleId: s.id, Status: status, Revision: 3, Reason: "Pay: 502",
		ScheduledAt: timestamppb.New(at), StartedAt: timestamppb.New(at), FinishedAt: timestamppb.New(at.Add(time.Second)),
	}
}

func (f *fixture) apply(t *testing.T, r *v1.Run) *v1.Run {
	t.Helper()
	f.position++
	if err := f.alerts.Apply(t.Context(), f.position, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) deliveries(t *testing.T) []*v1.Delivery {
	t.Helper()
	resp, err := f.client().ListDeliveries(t.Context(), &v1.ListDeliveriesRequest{ProjectId: f.project})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetDeliveries()
}

func (f *fixture) kinds(t *testing.T) string {
	t.Helper()
	var out []string
	for _, d := range f.deliveries(t) {
		out = append(out, strings.TrimPrefix(d.GetKind().String(), "ALERT_KIND_"))
	}
	slices.Reverse(out)
	return strings.Join(out, " ")
}

func (f *fixture) settled(t *testing.T) []*v1.Delivery {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		list := f.deliveries(t)
		if !slices.ContainsFunc(list, func(d *v1.Delivery) bool { return d.GetStatus() == v1.DeliveryStatus_DELIVERY_STATUS_PENDING }) {
			return list
		}
	}
	t.Fatal("deliveries are still pending")
	return nil
}

const (
	passed  = v1.RunStatus_RUN_STATUS_PASSED
	fell    = v1.RunStatus_RUN_STATUS_FAILED
	timeout = v1.RunStatus_RUN_STATUS_TIMED_OUT
	lost    = v1.RunStatus_RUN_STATUS_LOST
	skipped = v1.RunStatus_RUN_STATUS_SKIPPED
)

func TestAlertAndRecoveryOnce(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 3)
	s := f.schedule()
	for _, status := range []v1.RunStatus{passed, fell, timeout, skipped, passed, fell, fell, skipped, lost, fell, fell, skipped, passed, passed} {
		f.apply(t, s.make(status))
	}
	if got := f.kinds(t); got != "FAILURE RECOVERY" {
		t.Fatalf("decisions %q", got)
	}
}

func TestSchedulesAreCountedApart(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 2)
	a, b := f.schedule(), f.schedule()
	b.scen = a.scen // тот же сценарий из двух мест
	for range 3 {
		f.apply(t, a.make(fell))
		f.apply(t, b.make(passed))
	}
	manual := a.make(fell)
	manual.ScheduleId = ""
	f.apply(t, manual)
	if got := f.kinds(t); got != "FAILURE" {
		t.Fatalf("decisions %q", got)
	}
}

func TestCorrectedResult(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 1)
	s := f.schedule()
	run := f.apply(t, s.make(lost))
	run.Status, run.Revision = passed, 4
	f.apply(t, run)
	if got := f.kinds(t); got != "FAILURE RECOVERY" {
		t.Fatalf("decisions %q", got)
	}
	// Исправили запуск, после которого уже был успешный: говорить не о чем.
	old := f.apply(t, s.make(lost))
	f.apply(t, s.make(passed))
	old.Status, old.Revision = passed, 4
	f.apply(t, old)
	if got := f.kinds(t); got != "FAILURE RECOVERY FAILURE RECOVERY" {
		t.Fatalf("decisions %q", got)
	}
}

func TestRepeatedRecordChangesNothing(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 2)
	s := f.schedule()
	r := f.apply(t, s.make(fell))
	for range 3 {
		if err := f.alerts.Apply(t.Context(), f.position, r); err != nil {
			t.Fatal(err)
		}
	}
	f.apply(t, r) // та же версия под новым номером
	if got := f.kinds(t); got != "" {
		t.Fatalf("decisions %q", got)
	}
	if p, err := f.alerts.Position(t.Context()); err != nil || p != 2 {
		t.Fatalf("position %d, %v", p, err)
	}
}

func TestNewChannelIsNotToldAboutThePast(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 1)
	s := f.schedule()
	old := s.make(fell)
	old.FinishedAt = timestamppb.New(time.Now().Add(-time.Hour))
	f.apply(t, old)
	if got := f.kinds(t); got != "" {
		t.Fatalf("decisions %q", got)
	}
}

func TestDeliveryRepeatsWithTheSameID(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 1)
	f.status = []int{500, 429}
	s := f.schedule()
	f.apply(t, s.make(fell))
	f.apply(t, s.make(passed))
	f.run(t)
	list := f.settled(t)
	recovery, failure := list[0], list[1]
	if failure.GetStatus() != v1.DeliveryStatus_DELIVERY_STATUS_SENT || failure.GetAttempts() != 3 || failure.GetScenarioName() != "Checkout" || recovery.GetAttempts() != 1 {
		t.Fatalf("%v\n%v", failure, recovery)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.got) != 4 || f.got[0] != f.got[1] || f.got[1] != f.got[2] || !strings.HasPrefix(f.got[0], failure.GetId()) || !strings.Contains(f.got[3], `"event":"recovery"`) {
		t.Fatalf("receiver got\n%s", strings.Join(f.got, "\n"))
	}
}

func TestDeliveryGivesUp(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 1)
	f.scenarios.down = true
	f.run(t)
	for _, tc := range []struct {
		answers  []int
		attempts int32
		detail   string
	}{
		{[]int{404}, 1, "HTTP 404"},
		{[]int{500, 503, 500}, 3, "HTTP 500"},
	} {
		f.mu.Lock()
		f.status = tc.answers
		f.mu.Unlock()
		f.apply(t, f.schedule().make(fell))
		if d := f.settled(t)[0]; d.GetStatus() != v1.DeliveryStatus_DELIVERY_STATUS_FAILED || d.GetAttempts() != tc.attempts || d.GetLastError() != tc.detail {
			t.Errorf("%v", d)
		}
	}
}

func TestSlowReceiverHoldsOnlyItself(t *testing.T) {
	f := start(t)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	if _, err := f.client().CreateChannel(t.Context(), &v1.CreateChannelRequest{
		ProjectId: f.project, Name: "slow", Target: &v1.Target{Kind: &v1.Target_Webhook{Webhook: &v1.Webhook{Url: slow.URL}}},
	}); err != nil {
		t.Fatal(err)
	}
	f.channel(t, "fast", 1)
	f.run(t)
	for range 10 { // больше, чем работников
		f.apply(t, f.schedule().make(fell))
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		n := len(f.got)
		f.mu.Unlock()
		if n == 10 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("fast receiver waits for the slow one")
		}
	}
}

func TestChannelsHideSecretsAndKeepThem(t *testing.T) {
	f := start(t)
	c := f.channel(t, "hook", 1)
	if w := c.GetTarget().GetWebhook(); w.GetSigningKey() != "" || w.GetUrl() != f.hook || !c.GetEnabled() || c.GetFailureThreshold() != 1 {
		t.Fatalf("%v", c)
	}
	var raw string
	if err := f.db.QueryRow(t.Context(), "SELECT encode(sealed, 'escape') || address FROM channels").Scan(&raw); err != nil || strings.Contains(raw, "key") {
		t.Fatalf("%q, %v", raw, err)
	}
	update := &v1.UpdateChannelRequest{Id: c.GetId(), Name: "renamed", FailureThreshold: 5, Enabled: true, Target: &v1.Target{Kind: &v1.Target_Webhook{Webhook: &v1.Webhook{Url: f.hook + "/new"}}}}
	if _, err := f.client().UpdateChannel(t.Context(), update); err != nil {
		t.Fatal(err)
	}
	var signed string
	stored, err := f.worker.Channels.Get(t.Context(), c.GetId())
	if signed = stored.Target.Secret; err != nil || signed != "key" || stored.Target.Address != f.hook+"/new" || stored.Threshold != 5 {
		t.Fatalf("%+v, %v", stored, err)
	}
	// Другой вид канала требует своего секрета.
	update.Target = &v1.Target{Kind: &v1.Target_Slack{Slack: &v1.Slack{}}}
	_, err = f.client().UpdateChannel(t.Context(), update)
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)

	resp, err := f.client().TestChannel(t.Context(), &v1.TestChannelRequest{Id: c.GetId()})
	if err != nil || !resp.GetOk() || resp.GetDetail() != "HTTP 200" {
		t.Fatalf("%v, %v", resp, err)
	}
	f.status = []int{403}
	resp, err = f.client().TestChannel(t.Context(), &v1.TestChannelRequest{Id: c.GetId()})
	if err != nil || resp.GetOk() || resp.GetDetail() != "HTTP 403" {
		t.Fatalf("%v, %v", resp, err)
	}
}

func TestDisabledChannelIsSilent(t *testing.T) {
	f := start(t)
	c := f.channel(t, "hook", 1)
	s := f.schedule()
	f.apply(t, s.make(fell))
	if _, err := f.client().UpdateChannel(t.Context(), &v1.UpdateChannelRequest{Id: c.GetId(), Name: "hook", Target: c.GetTarget()}); err != nil {
		t.Fatal(err)
	}
	f.apply(t, s.make(passed))
	f.run(t)
	if list := f.settled(t); len(list) != 1 || list[0].GetLastError() != "channel is turned off" {
		t.Fatalf("%v", list)
	}
	if _, err := f.client().DeleteChannel(t.Context(), &v1.DeleteChannelRequest{Id: c.GetId()}); err != nil {
		t.Fatal(err)
	}
	f.apply(t, s.make(fell))
	if list := f.deliveries(t); len(list) != 0 {
		t.Fatalf("%v", list)
	}
}

func TestBadRequestsAndAccess(t *testing.T) {
	f := start(t)
	hook := func(url string) *v1.Target {
		return &v1.Target{Kind: &v1.Target_Webhook{Webhook: &v1.Webhook{Url: url}}}
	}
	for name, req := range map[string]*v1.CreateChannelRequest{
		"no name":       {Target: hook("https://e.com")},
		"no target":     {Name: "x"},
		"bad url":       {Name: "x", Target: hook("ftp://e.com")},
		"login in url":  {Name: "x", Target: hook("https://u:p@e.com")},
		"threshold":     {Name: "x", Target: hook("https://e.com"), FailureThreshold: 21},
		"telegram":      {Name: "x", Target: &v1.Target{Kind: &v1.Target_Telegram{Telegram: &v1.Telegram{BotToken: "x", ChatId: "1"}}}},
		"telegram chat": {Name: "x", Target: &v1.Target{Kind: &v1.Target_Telegram{Telegram: &v1.Telegram{BotToken: "123456789:AAEhBOweik6ad9r_QXMENQjcrGbqCr4K-bc", ChatId: "me"}}}},
	} {
		req.ProjectId = f.project
		if _, err := f.client().CreateChannel(t.Context(), req); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := f.channel(t, "hook", 1)
	_, err := f.client().CreateChannel(t.Context(), &v1.CreateChannelRequest{ProjectId: f.project, Name: "hook", Target: hook("https://e.com")})
	rpctest.WantCode(t, err, connect.CodeAlreadyExists)

	stranger := canaryguardv1connect.NewChannelServiceClient(f.As(rpctest.Key("k", []string{id.New()}, auth.ChannelsRead, auth.ChannelsWrite)))
	_, err = stranger.TestChannel(t.Context(), &v1.TestChannelRequest{Id: c.GetId()})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	_, err = stranger.DeleteChannel(t.Context(), &v1.DeleteChannelRequest{Id: c.GetId()})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	_, err = stranger.ListDeliveries(t.Context(), &v1.ListDeliveriesRequest{ProjectId: f.project})
	rpctest.WantCode(t, err, connect.CodeNotFound)
	reader := canaryguardv1connect.NewChannelServiceClient(f.As(rpctest.Key("k", []string{f.project}, auth.ChannelsRead)))
	_, err = reader.DeleteChannel(t.Context(), &v1.DeleteChannelRequest{Id: c.GetId()})
	rpctest.WantCode(t, err, connect.CodePermissionDenied)
}

func TestDeliveryPages(t *testing.T) {
	f := start(t)
	f.channel(t, "hook", 1)
	for range 5 {
		f.apply(t, f.schedule().make(fell))
	}
	seen := map[string]bool{}
	token := ""
	for page := 0; ; page++ {
		resp, err := f.client().ListDeliveries(t.Context(), &v1.ListDeliveriesRequest{ProjectId: f.project, PageSize: 2, PageToken: token})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range resp.GetDeliveries() {
			seen[d.GetId()] = true
		}
		if token = resp.GetNextPageToken(); token == "" {
			if page != 2 || len(seen) != 5 {
				t.Fatalf("%d pages, %d deliveries", page+1, len(seen))
			}
			break
		}
	}
	_, err := f.client().ListDeliveries(t.Context(), &v1.ListDeliveriesRequest{ProjectId: f.project, PageToken: "x"})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}
