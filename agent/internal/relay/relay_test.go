package relay_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
	"go.truskovsky.ru/canaryguard/agent/internal/outbox"
	"go.truskovsky.ru/canaryguard/agent/internal/relay"
)

type fixture struct {
	url      string
	sessions *relay.Sessions
}

func start(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	events, err := outbox.OpenEvents(dir, http.DefaultClient, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	files, err := outbox.OpenFiles(dir, http.DefaultClient, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = events.Close(), files.Close() })
	f := &fixture{sessions: relay.NewSessions()}
	h, err := (&relay.Relay{Sessions: f.sessions, Events: events, Files: files}).Handler()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fixture) ingest(token string, events ...*v1.Event) (*v1.IngestResponse, error) {
	c := canaryguardv1connect.NewTelemetryServiceClient(rpc.External(http.DefaultClient, f.url, token))
	return c.Ingest(context.Background(), &v1.IngestRequest{Events: events})
}

func heartbeat() *v1.Event {
	return &v1.Event{Kind: &v1.Event_Heartbeat{Heartbeat: &v1.Heartbeat{}}}
}

func TestOnlyRunningTestsAreHeard(t *testing.T) {
	f := start(t)
	a, b := f.sessions.Open(id.New(), "platform-a"), f.sessions.Open(id.New(), "platform-b")
	for _, s := range []*relay.Session{a, b} {
		if resp, err := f.ingest(s.Token, heartbeat()); err != nil || resp.GetAccepted() != 1 {
			t.Fatalf("%v, %v", resp, err)
		}
	}
	a.Close()
	for _, token := range []string{a.Token, "platform-b", "cg_wrong", "x"} {
		_, err := f.ingest(token, heartbeat())
		rpctest.WantCode(t, err, connect.CodeUnauthenticated)
	}
	if _, err := f.ingest(b.Token, heartbeat()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.Token, "platform") {
		t.Fatal("platform token is visible to the test")
	}
}

func TestAnswersLikeThePlatform(t *testing.T) {
	f := start(t)
	s := f.sessions.Open(id.New(), "p")
	resp, err := f.ingest(s.Token, heartbeat(), &v1.Event{},
		&v1.Event{Kind: &v1.Event_StepFail{StepFail: &v1.StepFail{Step: "Pay", Error: "HTTP 502"}}},
		&v1.Event{Kind: &v1.Event_StepFail{StepFail: &v1.StepFail{Step: "Later"}}})
	if err != nil || resp.GetAccepted() != 3 || len(resp.GetRejected()) != 1 || resp.GetRejected()[0].GetIndex() != 1 {
		t.Fatalf("%v, %v", resp, err)
	}
	if got := s.Failure(); got != "Pay: HTTP 502" {
		t.Fatalf("failure %q", got)
	}
	_, err = f.ingest(s.Token)
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
	_, err = f.ingest(s.Token, &v1.Event{Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: strings.Repeat("x", 1<<20)}}})
	rpctest.WantCode(t, err, connect.CodeInvalidArgument)
}

func TestFiles(t *testing.T) {
	f := start(t)
	s := f.sessions.Open(id.New(), "p")
	put := func(token string, body []byte) int {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, f.url+"/files/shot.png?step=Pay", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	before := s.LastActivity()
	time.Sleep(5 * time.Millisecond)
	if code := put(s.Token, []byte("x")); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if !s.LastActivity().After(before) {
		t.Fatal("file is not a sign of life")
	}
	if code := put("cg_wrong", []byte("x")); code != http.StatusUnauthorized {
		t.Fatalf("status %d", code)
	}
	if code := put(s.Token, make([]byte, outbox.MaxFile+1)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", code)
	}
}
