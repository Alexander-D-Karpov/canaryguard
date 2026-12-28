package ingest_test

import (
	"context"
	"fmt"
	"io"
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
	"go.akarpov.ru/canaryguard/common/queue"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.akarpov.ru/canaryguard/telemetry/internal/forward"
	"go.akarpov.ru/canaryguard/telemetry/internal/ingest"
)

type history struct {
	canaryguardv1connect.UnimplementedHistoryServiceHandler

	mu     sync.Mutex
	events map[string][]string // запуск и id его событий
	down   bool
	poison string // такое событие history не принимает
}

func (h *history) AppendEvents(_ context.Context, req *v1.AppendEventsRequest) (*v1.AppendEventsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return nil, errs.Unavailable
	}
	for _, b := range req.GetBatches() {
		for _, e := range b.GetEvents() {
			if h.poison != "" && e.GetId() == h.poison {
				return nil, errs.Invalid
			}
		}
	}
	for _, b := range req.GetBatches() {
	next:
		for _, e := range b.GetEvents() {
			for _, seen := range h.events[b.GetRunId()] {
				if seen == e.GetId() {
					continue next
				}
			}
			h.events[b.GetRunId()] = append(h.events[b.GetRunId()], e.GetId())
		}
	}
	return &v1.AppendEventsResponse{}, nil
}

func (h *history) set(change func(*history)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(h)
}

func (h *history) wait(t *testing.T, run string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		h.mu.Lock()
		got := append([]string(nil), h.events[run]...)
		h.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("history has %d events of %s, want %d", len(got), run, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type fixture struct {
	*rpctest.Server
	history *history
	queue   *queue.Queue
	dir     string
	stop    func()
	forward func()
}

func start(t *testing.T, limit int64) *fixture {
	t.Helper()
	f := &fixture{history: &history{events: map[string][]string{}}, dir: t.TempDir()}
	f.open(t, limit)
	srv := &ingest.Server{}
	f.Server = rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterTelemetryServiceHandler(s, srv)
		canaryguardv1connect.RegisterHistoryServiceHandler(s, f.history)
	})
	srv.Queue = f.queue
	f.forward = func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		fw := &forward.Forwarder{Queue: f.queue, History: canaryguardv1connect.NewHistoryServiceClient(f.Service())}
		go func() { defer close(done); _ = fw.Run(ctx) }()
		f.stop = func() { cancel(); <-done; f.stop = func() {} }
	}
	t.Cleanup(func() {
		if f.stop != nil {
			f.stop()
		}
		_ = f.queue.Close()
	})
	return f
}

func (f *fixture) open(t *testing.T, limit int64) {
	t.Helper()
	q, err := queue.Open(f.dir, queue.Options{Limit: limit, Segment: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	f.queue = q
}

func (f *fixture) client(run string) canaryguardv1connect.TelemetryServiceClient {
	return canaryguardv1connect.NewTelemetryServiceClient(f.As(auth.ForRun(run, "p1", "s1")))
}

func events(prefix string, from, n int) []*v1.Event {
	out := make([]*v1.Event, n)
	for i := range out {
		out[i] = &v1.Event{Id: fmt.Sprint(prefix, from+i), Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: "line"}}}
	}
	return out
}

func wantOrder(t *testing.T, got []string, prefix string, n int) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("%d events, want %d", len(got), n)
	}
	for i, id := range got {
		if id != fmt.Sprint(prefix, i) {
			t.Fatalf("event %d is %s", i, id)
		}
	}
}

func TestCurlExample(t *testing.T) {
	f := start(t, 1<<20)
	f.forward()
	for _, body := range []string{
		`{"events":[{"step_pass":{"step":"Логин","duration_ms":184}}]}`,
		`{"events":[{"stepPass":{"step":"Логин","durationMs":184}}]}`,
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL+"/canaryguard.v1.TelemetryService/Ingest", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.Token(auth.ForRun("r1", "p1", "s1")))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		answer, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(answer) != `{"accepted":1}` {
			t.Fatalf("%d %s", resp.StatusCode, answer)
		}
	}
	f.history.wait(t, "r1", 2)
}

// history лежит, события копятся, процесс перезапускают. Потом приходят все, по
// одному разу и по порядку.
func TestNothingIsLostAcrossRestart(t *testing.T) {
	f := start(t, 64<<20)
	f.history.set(func(h *history) { h.down = true })
	f.forward()
	const batches, size = 12, 250
	for i := range batches {
		for _, run := range []string{"a", "b"} {
			if _, err := f.client(run).Ingest(t.Context(), &v1.IngestRequest{Events: events(run, i*size, size)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.stop()
	if err := f.queue.Close(); err != nil {
		t.Fatal(err)
	}
	f.open(t, 64<<20)
	f.history.set(func(h *history) { h.down = false })
	f.forward()
	for _, run := range []string{"a", "b"} {
		wantOrder(t, f.history.wait(t, run, batches*size), run, batches*size)
	}
}

func TestPoisonDoesNotStopTheRest(t *testing.T) {
	f := start(t, 1<<20)
	f.history.set(func(h *history) { h.poison = "a7" })
	for _, run := range []string{"a", "b"} {
		if _, err := f.client(run).Ingest(t.Context(), &v1.IngestRequest{Events: events(run, 0, 20)}); err != nil {
			t.Fatal(err)
		}
	}
	f.forward()
	wantOrder(t, f.history.wait(t, "b", 20), "b", 20)
	if got := f.history.wait(t, "a", 19); len(got) != 19 || got[7] != "a8" {
		t.Fatalf("events of a: %v", got)
	}
}

func TestFullQueueAsksToWait(t *testing.T) {
	f := start(t, 8<<10)
	f.history.set(func(h *history) { h.down = true })
	client := f.client("r1")
	var err error
	sent := 0
	for ; err == nil && sent < 1000; sent++ {
		_, err = client.Ingest(t.Context(), &v1.IngestRequest{Events: events("x", sent*10, 10)})
	}
	rpctest.WantCode(t, err, connect.CodeResourceExhausted)

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL+"/canaryguard.v1.TelemetryService/Ingest",
		strings.NewReader(`{"events":[{"log_chunk":{"text":"`+strings.Repeat("x", 2000)+`"}}]}`))
	req.Header.Set("Authorization", "Bearer "+f.Token(auth.ForRun("r1", "p1", "s1")))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "5" {
		t.Fatalf("%d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	f.history.set(func(h *history) { h.down = false })
	f.forward()
	f.history.wait(t, "r1", (sent-1)*10)
	if _, err := client.Ingest(t.Context(), &v1.IngestRequest{Events: events("y", 0, 1)}); err != nil {
		t.Fatalf("after the queue is empty: %v", err)
	}
}

func TestWhoMayWrite(t *testing.T) {
	f := start(t, 1<<20)
	for name, who := range map[string]auth.Principal{
		"user": rpctest.User, "key": rpctest.Key("k", nil, auth.Grantable...),
	} {
		_, err := canaryguardv1connect.NewTelemetryServiceClient(f.As(who)).Ingest(t.Context(), &v1.IngestRequest{Events: events("x", 0, 1)})
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	client := f.client("r1")
	_, err := client.Ingest(t.Context(), &v1.IngestRequest{Events: events("x", 0, 501)})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
	_, err = client.Ingest(t.Context(), &v1.IngestRequest{Events: []*v1.Event{{Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: strings.Repeat("x", 3<<20)}}}}})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}
