package rpc_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/rpc"
)

const serviceToken = "service-token"

type control struct {
	canaryguardv1connect.UnimplementedAuthServiceHandler
	calls int
}

func (c *control) VerifyKey(_ context.Context, req *v1.VerifyKeyRequest) (*v1.VerifyKeyResponse, error) {
	c.calls++
	if req.GetSecret() != "cg_reader" {
		return nil, fmt.Errorf("key: %w", errs.Unauthenticated)
	}
	return &v1.VerifyKeyResponse{KeyId: "k1", Grant: &v1.Grant{
		Scopes: []string{"runs:read"}, ProjectIds: []string{"p1"},
	}}, nil
}

type telemetry struct {
	canaryguardv1connect.UnimplementedTelemetryServiceHandler
	got  []*v1.Event
	run  string
	full bool
}

func (s *telemetry) Ingest(ctx context.Context, req *v1.IngestRequest) (*v1.IngestResponse, error) {
	if s.full {
		return nil, fmt.Errorf("queue: %w", errs.Exhausted)
	}
	s.got, s.run = req.GetEvents(), auth.From(ctx).RunID
	return &v1.IngestResponse{Accepted: int32(len(s.got))}, nil
}

type runs struct {
	canaryguardv1connect.UnimplementedRunServiceHandler
}

func (runs) GetRun(ctx context.Context, req *v1.GetRunRequest) (*v1.GetRunResponse, error) {
	if req.GetId() == "secret" {
		return nil, errors.New("password=hunter2")
	}
	if err := auth.From(ctx).CheckProject(req.GetId()); err != nil {
		return nil, err
	}
	return &v1.GetRunResponse{Run: &v1.Run{Id: req.GetId()}}, nil
}

func (runs) WatchFinished(_ context.Context, req *v1.WatchFinishedRequest, stream canaryguardv1connect.RunServiceWatchFinishedServerStream) error {
	for i := range int64(3) {
		if err := stream.Send(&v1.WatchFinishedResponse{Position: req.GetAfter() + i + 1}); err != nil {
			return err
		}
	}
	return nil
}

type history struct {
	canaryguardv1connect.UnimplementedHistoryServiceHandler
	sent, left chan struct{}
}

// waitForClient это запуск, в котором ничего не происходит. Клиент уже закрыл
// свою сторону потока, но страница ещё открыта.
func (h history) waitForClient(ctx context.Context, stream canaryguardv1connect.HistoryServiceWatchRunServerStream) error {
	if _, err := stream.Receive(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("second receive: %w", err)
	}
	if err := stream.Send(&v1.WatchRunResponse{Update: &v1.WatchRunResponse_Event{Event: &v1.StoredEvent{Position: 1}}}); err != nil {
		return err
	}
	close(h.sent)
	<-ctx.Done()
	close(h.left)
	return ctx.Err()
}

func (h history) WatchRun(ctx context.Context, stream canaryguardv1connect.HistoryServiceWatchRunServerStream) error {
	req, err := stream.Receive()
	if err != nil {
		return err
	}
	if req.GetRunId() == "quiet" {
		return h.waitForClient(ctx, stream)
	}
	for i := range int64(3) {
		event := &v1.StoredEvent{Position: req.GetAfter() + i + 1}
		if err := stream.Send(&v1.WatchRunResponse{Update: &v1.WatchRunResponse_Event{Event: event}}); err != nil {
			return err
		}
	}
	return nil
}

type fixture struct {
	url       string
	signer    *auth.Signer
	control   *control
	telemetry *telemetry
	history   history
}

func start(t *testing.T) *fixture {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewSigner(base64.StdEncoding.EncodeToString(private.Seed()))
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewVerifier(base64.StdEncoding.EncodeToString(public))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{url: "http://" + ln.Addr().String(), signer: signer, control: &control{}, telemetry: &telemetry{},
		history: history{sent: make(chan struct{}), left: make(chan struct{})}}

	server := rpc.NewServer(&auth.Authenticator{
		Tokens: verifier, ServiceToken: serviceToken,
		Keys: auth.NewRemoteKeys(rpc.Internal(f.url, serviceToken)),
	})
	canaryguardv1connect.RegisterAuthServiceHandler(server, f.control)
	canaryguardv1connect.RegisterTelemetryServiceHandler(server, f.telemetry)
	canaryguardv1connect.RegisterRunServiceHandler(server, runs{})
	canaryguardv1connect.RegisterHistoryServiceHandler(server, f.history)
	mux := app.NewMux()
	if err := rpc.Mount(mux, server, rpc.WebSocket()...); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.ServeListener(ctx, ln, mux) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return f
}

func (f *fixture) runs(credential string) canaryguardv1connect.RunServiceClient {
	return canaryguardv1connect.NewRunServiceClient(rpc.External(http.DefaultClient, f.url, credential))
}

// Тест без SDK шлёт событие одним curl, поэтому имена полей как в proto должны
// работать наравне с camelCase.
func TestIngestWithPlainJSON(t *testing.T) {
	f := start(t)
	token, err := f.signer.Sign(auth.ForRun("r1", "p1", "s1"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"events":[{"step_pass":{"step":"Login","duration_ms":184}},{"logChunk":{"text":"ok"}}]}`
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, f.url+"/canaryguard.v1.TelemetryService/Ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(answer), `"accepted":2`) {
		t.Fatalf("%d %s", resp.StatusCode, answer)
	}
	if f.telemetry.run != "r1" || f.telemetry.got[0].GetStepPass().GetDurationMs() != 184 {
		t.Fatalf("run %q, events %v", f.telemetry.run, f.telemetry.got)
	}
}

func TestScopesAndProjects(t *testing.T) {
	f := start(t)
	runToken, _ := f.signer.Sign(auth.ForRun("r1", "p1", "s1"), time.Minute)
	expired, _ := f.signer.Sign(auth.Principal{Kind: auth.User, ID: "u1"}, -time.Minute)
	user, _ := f.signer.Sign(auth.Principal{Kind: auth.User, ID: "u1"}, time.Minute)

	for name, tc := range map[string]struct {
		credential, run string
		want            connect.Code
	}{
		"key reads its project":        {"cg_reader", "p1", 0},
		"key cannot see other project": {"cg_reader", "p2", connect.CodeNotFound},
		"unknown key":                  {"cg_other", "p1", connect.CodeUnauthenticated},
		"run token only writes events": {runToken, "p1", connect.CodePermissionDenied},
		"expired token":                {expired, "p1", connect.CodeUnauthenticated},
		"user sees everything":         {user, "p2", 0},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.runs(tc.credential).GetRun(t.Context(), &v1.GetRunRequest{Id: tc.run})
			if err == nil && tc.want == 0 {
				return
			}
			if connect.CodeOf(err) != tc.want {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := f.runs("cg_reader").StartRun(t.Context(), &v1.StartRunRequest{}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("start with a read-only key: %v", err)
	}
}

func TestKeyAnswerIsCached(t *testing.T) {
	f := start(t)
	for range 5 {
		if _, err := f.runs("cg_reader").GetRun(t.Context(), &v1.GetRunRequest{Id: "p1"}); err != nil {
			t.Fatal(err)
		}
	}
	if f.control.calls != 1 {
		t.Fatalf("control was asked %d times, want 1", f.control.calls)
	}
}

func TestInternalErrorsAreHidden(t *testing.T) {
	f := start(t)
	_, err := f.runs("cg_reader").GetRun(t.Context(), &v1.GetRunRequest{Id: "secret"})
	if connect.CodeOf(err) != connect.CodeInternal || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

func TestInternalMethodsNeedServiceToken(t *testing.T) {
	f := start(t)
	user, _ := f.signer.Sign(auth.Principal{Kind: auth.User, ID: "u1"}, time.Minute)
	stream, err := f.runs(user).WatchFinished(t.Context(), &v1.WatchFinishedRequest{})
	if err == nil {
		_, err = stream.Receive()
	}
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("err = %v, want permission denied", err)
	}

	service := canaryguardv1connect.NewRunServiceClient(rpc.Internal(f.url, serviceToken))
	stream, err = service.WatchFinished(t.Context(), &v1.WatchFinishedRequest{After: 7})
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for {
		msg, err := stream.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, msg.GetPosition())
	}
	if fmt.Sprint(got) != "[8 9 10]" {
		t.Fatalf("positions %v", got)
	}
}

func TestWatchRunOverWebSocket(t *testing.T) {
	f := start(t)
	watch := func(credential string) ([]int64, error) {
		client := canaryguardv1connect.NewHistoryServiceClient(
			rpc.External(http.DefaultClient, f.url, credential, connecthttp.WithWebSocket()))
		stream, err := client.WatchRun(t.Context())
		if err != nil {
			return nil, err
		}
		if err := stream.Send(&v1.WatchRunRequest{RunId: "r1", After: 4}); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		var got []int64
		for {
			msg, err := stream.Receive()
			if errors.Is(err, io.EOF) {
				return got, nil
			}
			if err != nil {
				return got, err
			}
			got = append(got, msg.GetEvent().GetPosition())
		}
	}
	got, err := watch("cg_reader")
	if err != nil || fmt.Sprint(got) != "[5 6 7]" {
		t.Fatalf("positions %v, %v", got, err)
	}
	if _, err := watch("cg_other"); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("err = %v, want unauthenticated", err)
	}
}

// Браузер шлёт один запрос и закрывает свою сторону. Конец чтения не значит,
// что человек ушёл: об этом говорит только отмена контекста.
func TestWatchRunOutlivesClientHalfClose(t *testing.T) {
	f := start(t)
	client := canaryguardv1connect.NewHistoryServiceClient(
		rpc.External(http.DefaultClient, f.url, "cg_reader", connecthttp.WithWebSocket()))
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	stream, err := client.WatchRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&v1.WatchRunRequest{RunId: "quiet"}); err != nil {
		t.Fatal(err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if msg, err := stream.Receive(); err != nil || msg.GetEvent().GetPosition() != 1 {
		t.Fatalf("after half-close: %v, %v", msg, err)
	}
	select {
	case <-f.history.left:
		t.Fatal("server took half-close for a closed page")
	case <-time.After(300 * time.Millisecond):
	}
	leave()
	select {
	case <-f.history.left:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not notice that the page was closed")
	}
}

// 429 значит «повторите позже», поэтому слишком большой запрос его получать не
// должен: клиент повторял бы его вечно.
func TestTooLargeRequestIsNotRetryable(t *testing.T) {
	f := start(t)
	token, _ := f.signer.Sign(auth.ForRun("r1", "p1", "s1"), time.Minute)
	client := canaryguardv1connect.NewTelemetryServiceClient(rpc.External(http.DefaultClient, f.url, token))
	send := func(size int) error {
		_, err := client.Ingest(t.Context(), &v1.IngestRequest{Events: []*v1.Event{{
			Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: strings.Repeat("x", size)}}}}})
		return err
	}
	if err := send(3 << 20); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("too large: %v, want invalid argument", err)
	}
	f.telemetry.full = true
	if err := send(1); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("queue is full: %v, want resource exhausted", err)
	}
}

// Чужая страница не должна открыть поток с cookie пользователя.
func TestWebSocketRejectsForeignOrigin(t *testing.T) {
	f := start(t)
	handshake := func(origin string) int {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/canaryguard.v1.HistoryService/WatchRun", nil)
		for k, v := range map[string]string{
			"Connection": "Upgrade", "Upgrade": "websocket", "Origin": origin,
			"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
			"Sec-WebSocket-Protocol": "connectrpc.1+json",
		} {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := handshake("https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("foreign origin got %d, want 403", code)
	}
	if code := handshake(f.url); code != http.StatusSwitchingProtocols {
		t.Fatalf("own origin got %d, want 101", code)
	}
}
