package outbox_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.truskovsky.ru/canaryguard/agent/internal/outbox"
)

type platform struct {
	canaryguardv1connect.UnimplementedTelemetryServiceHandler
	canaryguardv1connect.UnimplementedAgentServiceHandler

	mu       sync.Mutex
	down     map[string]error // ответ для запуска, "" для всех
	got      map[string][]string
	calls    int
	poison   string
	results  []*v1.CompleteJobRequest
	files    map[string][]byte
	fileCode []int // ответы на загрузку по очереди, 0 значит принять
	order    []string
}

func (p *platform) fail(run string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down[run] = err
}

func (p *platform) Ingest(ctx context.Context, req *v1.IngestRequest) (*v1.IngestResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	run := auth.From(ctx).RunID
	p.calls++
	for _, key := range []string{"", run} {
		if err := p.down[key]; err != nil {
			return nil, err
		}
	}
	if len(req.GetEvents()) > 500 {
		return nil, fmt.Errorf("too many: %w", errs.Invalid)
	}
	for _, e := range req.GetEvents() {
		if p.poison != "" && e.GetId() == p.poison {
			return nil, fmt.Errorf("poison: %w", errs.Invalid)
		}
	}
	for _, e := range req.GetEvents() {
		p.got[run] = append(p.got[run], e.GetId())
	}
	p.order = append(p.order, "events")
	return &v1.IngestResponse{Accepted: int32(len(req.GetEvents()))}, nil
}

func (p *platform) CompleteJob(_ context.Context, req *v1.CompleteJobRequest) (*v1.CompleteJobResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.down["results"]; err != nil {
		return nil, err
	}
	p.results = append(p.results, req)
	p.order = append(p.order, "result")
	return &v1.CompleteJobResponse{}, nil
}

func (p *platform) putFile(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	code := 0
	if len(p.fileCode) > 0 {
		code, p.fileCode = p.fileCode[0], p.fileCode[1:]
	}
	if code == 0 || code == http.StatusTeapot { // 418: файл принят, ответ потерялся
		p.files[r.Header.Get("Idempotency-Key")] = body
	}
	switch code {
	case 0:
	case http.StatusTeapot:
		panic(http.ErrAbortHandler)
	default:
		w.WriteHeader(code)
	}
}

func (p *platform) unique(run string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, e := range p.got[run] {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

type fixture struct {
	*platform
	server  *rpctest.Server
	dir     string
	events  *outbox.Events
	files   *outbox.Files
	results *outbox.Results
	tokens  map[string]string
	stop    func()
}

func newPlatform(t *testing.T) *fixture {
	t.Helper()
	p := &platform{down: map[string]error{}, got: map[string][]string{}, files: map[string][]byte{}}
	return &fixture{platform: p, dir: t.TempDir(), tokens: map[string]string{}, server: rpctest.New(t, func(s *connect.Server) {
		canaryguardv1connect.RegisterTelemetryServiceHandler(s, p)
		canaryguardv1connect.RegisterAgentServiceHandler(s, p)
	}, rpctest.WithKeys(agentKey{}), rpctest.WithRoutes(func(s *rpctest.Server, mux *http.ServeMux) {
		mux.Handle("PUT /files/{name}", s.Auth.Require(auth.TelemetryWrite, http.HandlerFunc(p.putFile)))
	}))}
}

type agentKey struct{}

func (agentKey) VerifyKey(context.Context, string) (auth.Principal, error) {
	return rpctest.Key("agent", nil, auth.JobsExecute), nil
}

// open запускает очереди в той же папке: так же, как после перезапуска агента.
func (f *fixture) open(t *testing.T, run bool) {
	t.Helper()
	var err error
	if f.events, err = outbox.OpenEvents(f.dir, http.DefaultClient, f.server.URL); err != nil {
		t.Fatal(err)
	}
	if f.files, err = outbox.OpenFiles(f.dir, http.DefaultClient, f.server.URL); err != nil {
		t.Fatal(err)
	}
	agents := canaryguardv1connect.NewAgentServiceClient(f.server.With("cg_agent"))
	if f.results, err = outbox.OpenResults(f.dir, f.events, agents); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	if run {
		wg.Go(func() { _ = f.events.Run(ctx) })
		wg.Go(func() { _ = f.files.Run(ctx) })
		wg.Go(func() { _ = f.results.Run(ctx) })
	}
	f.stop = sync.OnceFunc(func() {
		cancel()
		wg.Wait()
		_, _, _ = f.events.Close(), f.files.Close(), f.results.Close()
	})
	t.Cleanup(f.stop)
}

func (f *fixture) token(run string) string {
	if f.tokens[run] == "" {
		f.tokens[run] = f.server.Token(auth.ForRun(run, "p", "s"))
	}
	return f.tokens[run]
}

func (f *fixture) put(t *testing.T, run string, ids ...string) {
	t.Helper()
	var batch []*v1.Event
	for _, e := range ids {
		batch = append(batch, &v1.Event{Id: e, Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: e}}})
	}
	if err := f.events.Put(run, f.token(run), batch); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

func numbered(n int) (ids []string) {
	for i := range n {
		ids = append(ids, fmt.Sprintf("e%04d", i))
	}
	return ids
}

func same(a, b []string) bool { return strings.Join(a, " ") == strings.Join(b, " ") }

func TestTwoRunsWhenOneIsRefused(t *testing.T) {
	f := newPlatform(t)
	f.fail("run-b", fmt.Errorf("busy: %w", errs.Exhausted))
	f.open(t, false)
	ids := numbered(40)
	for _, e := range ids {
		f.put(t, "run-a", e)
		f.put(t, "run-b", e)
	}
	f.stop()
	f.open(t, true)
	eventually(t, "run-a is delivered", func() bool { return same(f.unique("run-a"), ids) })
	if len(f.unique("run-b")) != 0 {
		t.Fatal("refused events were counted as delivered")
	}
	f.fail("run-b", nil)
	eventually(t, "run-b is delivered in order", func() bool { return same(f.unique("run-b"), ids) })
}

func TestOneBadEventDoesNotStopOthers(t *testing.T) {
	f := newPlatform(t)
	f.poison = "e0123"
	f.open(t, true)
	ids := numbered(500)
	f.put(t, "run", ids...)
	want := append(append([]string{}, ids[:123]...), ids[124:]...)
	eventually(t, "499 events are delivered", func() bool { return same(f.unique("run"), want) })
	f.put(t, "run", "after")
	eventually(t, "queue goes on", func() bool { return len(f.unique("run")) == 500 })
}

func TestManyRecordsAreSplitForThePlatform(t *testing.T) {
	f := newPlatform(t)
	f.open(t, false)
	var ids []string
	for i := range 30 {
		var batch []string
		for j := range 100 {
			batch = append(batch, fmt.Sprintf("e%d-%d", i, j))
		}
		f.put(t, "run", batch...)
		ids = append(ids, batch...)
	}
	f.stop()
	f.open(t, true)
	eventually(t, "all are delivered", func() bool { return same(f.unique("run"), ids) })
}

func TestExpiredTokenIsNotRepeatedForever(t *testing.T) {
	f := newPlatform(t)
	f.open(t, true)
	if err := f.events.Put("old", "expired", []*v1.Event{{Id: "x", Kind: &v1.Event_Heartbeat{Heartbeat: &v1.Heartbeat{}}}}); err != nil {
		t.Fatal(err)
	}
	f.put(t, "run", "next")
	eventually(t, "the next run is delivered", func() bool { return len(f.unique("run")) == 1 })
}

func TestResultWaitsForEventsButNotForever(t *testing.T) {
	f := newPlatform(t)
	f.open(t, true)
	f.put(t, "run", numbered(100)...)
	if err := f.results.Put(&v1.CompleteJobRequest{RunId: "run"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "result came", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.platform.results) == 1 })
	f.mu.Lock()
	if last := f.order[len(f.order)-1]; last != "result" {
		t.Fatalf("order %v", f.order)
	}
	f.mu.Unlock()

	// События не проходят, а итог всё равно должен дойти.
	f.fail("", fmt.Errorf("busy: %w", errs.Exhausted))
	f.put(t, "run", "stuck")
	if err := f.results.Put(&v1.CompleteJobRequest{RunId: "run2"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "result came without events", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.platform.results) == 2 })
}

func TestRefusedResultDoesNotBlockOthers(t *testing.T) {
	f := newPlatform(t)
	f.fail("results", fmt.Errorf("run is unknown: %w", errs.NotFound))
	f.open(t, true)
	_ = f.results.Put(&v1.CompleteJobRequest{RunId: "gone"})
	if !f.results.Drain(t.Context(), 5*time.Second) {
		t.Fatal("refused result is repeated")
	}
	f.fail("results", fmt.Errorf("down: %w", errs.Unavailable))
	_ = f.results.Put(&v1.CompleteJobRequest{RunId: "later"})
	time.Sleep(100 * time.Millisecond)
	f.fail("results", nil)
	eventually(t, "the next result came", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.platform.results) == 1 })
}

func TestEverythingSurvivesRestart(t *testing.T) {
	f := newPlatform(t)
	run := id.New()
	f.open(t, false)
	f.put(t, run, "a", "b")
	_ = f.results.Put(&v1.CompleteJobRequest{RunId: run})
	if _, err := f.files.Put(outbox.File{RunID: run, Token: f.token(run), Name: "a.txt", Key: "k"}, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.open(t, true)
	eventually(t, "all is delivered", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.got[run]) == 2 && len(f.platform.results) == 1 && string(f.platform.files["k"]) == "hello"
	})
}

func TestFileIsRepeatedWithTheSameKey(t *testing.T) {
	f := newPlatform(t)
	f.fileCode = []int{http.StatusTeapot, http.StatusServiceUnavailable, 0}
	f.open(t, true)
	run := id.New()
	content := bytes.Repeat([]byte("x"), 3<<20)
	first, err := f.files.Put(outbox.File{RunID: run, Token: f.token(run), Name: "отчёт №1.bin", Step: "Pay", Key: "k1"}, bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if !f.files.Drain(t.Context(), 15*time.Second) {
		t.Fatal("file is not sent")
	}
	f.mu.Lock()
	if len(f.platform.files) != 1 || !bytes.Equal(f.platform.files["k1"], content) {
		t.Fatalf("platform has %d files", len(f.platform.files))
	}
	f.mu.Unlock()
	if again, _ := f.files.Put(outbox.File{RunID: run, Token: f.token(run), Name: "a", Key: "k1"}, strings.NewReader("y")); again != first {
		t.Fatalf("id %s, then %s", first, again)
	}
	f.files.Drain(t.Context(), 5*time.Second)
	left, err := os.ReadDir(filepath.Join(f.dir, "files"))
	if err != nil || len(left) != 0 {
		t.Fatalf("%d files left on disk, %v", len(left), err)
	}
}

func TestRefusedFileIsDropped(t *testing.T) {
	f := newPlatform(t)
	f.fileCode = []int{http.StatusConflict, http.StatusRequestEntityTooLarge}
	f.open(t, true)
	run := id.New()
	for range 2 {
		if _, err := f.files.Put(outbox.File{RunID: run, Token: f.token(run), Name: "a"}, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	if !f.files.Drain(t.Context(), 5*time.Second) {
		t.Fatal("refused files are repeated")
	}
}
