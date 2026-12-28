package load

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
)

type platform struct {
	canaryguardv1connect.UnimplementedTelemetryServiceHandler
	canaryguardv1connect.UnimplementedProjectServiceHandler
	canaryguardv1connect.UnimplementedHistoryServiceHandler

	mu     sync.Mutex
	random *rand.Rand
	runs   map[string][]*v1.StoredEvent
	pos    int64
	break_ func(n int64) string // lose, repeat или пусто
	busy   float64
}

func (p *platform) Ingest(ctx context.Context, req *v1.IngestRequest) (*v1.IngestResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.random.Float64() < p.busy {
		return nil, fmt.Errorf("busy: %w", errs.Exhausted)
	}
	run := auth.From(ctx).RunID
	for _, e := range req.GetEvents() {
		p.pos++
		copies := 1
		if p.break_ != nil {
			switch p.break_(p.pos) {
			case "lose":
				copies = 0
			case "repeat":
				copies = 2
			}
		}
		for range copies {
			p.runs[run] = append(p.runs[run], &v1.StoredEvent{Position: p.pos, Event: e})
		}
	}
	return &v1.IngestResponse{Accepted: int32(len(req.GetEvents()))}, nil
}

func (p *platform) ListProjects(context.Context, *v1.ListProjectsRequest) (*v1.ListProjectsResponse, error) {
	return &v1.ListProjectsResponse{}, nil
}

func (p *platform) WatchRun(ctx context.Context, stream canaryguardv1connect.HistoryServiceWatchRunServerStream) error {
	req, err := stream.Receive()
	if err != nil {
		return err
	}
	p.mu.Lock()
	events := p.runs[req.GetRunId()]
	p.mu.Unlock()
	for i, e := range events {
		if e.GetPosition() <= req.GetAfter() {
			continue
		}
		if i%100 == 99 && req.GetAfter() == 0 {
			return fmt.Errorf("reconnect: %w", errs.Unavailable)
		}
		if err := stream.Send(&v1.WatchRunResponse{Update: &v1.WatchRunResponse_Event{Event: e}}); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func measure(t *testing.T, p *platform) Report {
	t.Helper()
	p.random, p.runs = rand.New(rand.NewPCG(1, 2)), map[string][]*v1.StoredEvent{}
	srv := rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterTelemetryServiceHandler(s, p)
		canaryguardv1connect.RegisterProjectServiceHandler(s, p)
		canaryguardv1connect.RegisterHistoryServiceHandler(s, p)
	}, rpctest.WithMount(rpc.WebSocket()...))
	canaries, err := NewCanaries(srv.PrivateKey, 10, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Run(t.Context(), Config{
		HTTP: http.DefaultClient, URL: srv.URL, Key: srv.Token(rpctest.User), Canaries: canaries,
		Rate: 1000, Duration: 3 * time.Second, Baseline: 300 * time.Millisecond, Quiet: time.Second, Seed: 1,
	}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestHealthyPlatform(t *testing.T) {
	r := measure(t, &platform{busy: 0.05})
	if !r.OK() || r.Accepted < 2900 || r.Busy == 0 || r.Control.Count < 25 {
		t.Fatalf("%s", r.Markdown())
	}
	if text := r.Markdown(); strings.Contains(text, "missed") || !strings.Contains(text, "| 1 |") {
		t.Fatal(text)
	}
}

func TestLostAndRepeatedEventsFail(t *testing.T) {
	r := measure(t, &platform{break_: func(n int64) string {
		switch {
		case n%1000 == 500:
			return "lose"
		case n%1000 == 700:
			return "repeat"
		}
		return ""
	}})
	if r.OK() || r.Stored.Missing < 2 || r.Stored.Extra < 2 || !strings.Contains(r.Markdown(), "**missed**") {
		t.Fatalf("%+v\n%s", r.Stored, r.Markdown())
	}
}

func TestSummary(t *testing.T) {
	var v []float64
	for i := range 100 {
		v = append(v, float64(99-i))
	}
	if got := summarize(v); got != (Latency{100, 50, 95, 99, 99}) {
		t.Fatalf("%+v", got)
	}
}
