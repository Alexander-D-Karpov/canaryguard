package stand

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
)

func TestImage(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"", "canaryguard/canary-http:local"},
		{"local", "canaryguard/canary-http:local"},
		{"e2e", "canaryguard/canary-http:e2e"},
	} {
		t.Setenv("CG_IMAGE_TAG", tc.tag)
		if got := Image("canary-http"); got != tc.want {
			t.Fatalf("tag %q got %q, want %q", tc.tag, got, tc.want)
		}
	}
}

type checkoutHistory struct {
	canaryguardv1connect.UnimplementedHistoryServiceHandler
	updates []*v1.WatchRunResponse
}

func (s checkoutHistory) WatchRun(_ context.Context, stream canaryguardv1connect.HistoryServiceWatchRunServerStream) error {
	if _, err := stream.Receive(); err != nil {
		return err
	}
	for _, m := range s.updates {
		if err := stream.Send(m); err != nil {
			return err
		}
	}
	return nil
}

func TestWatchCheckout(t *testing.T) {
	result := func(status v1.RunStatus) *v1.WatchRunResponse {
		return &v1.WatchRunResponse{Update: &v1.WatchRunResponse_Finished{Finished: &v1.Run{Status: status, Revision: 2}}}
	}
	event := func(e *v1.Event) *v1.WatchRunResponse {
		return &v1.WatchRunResponse{Update: &v1.WatchRunResponse_Event{Event: &v1.StoredEvent{Event: e}}}
	}
	passed := result(v1.RunStatus_RUN_STATUS_PASSED)
	failed := result(v1.RunStatus_RUN_STATUS_FAILED)
	line := event(&v1.Event{Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: "order"}}})
	end := event(&v1.Event{Kind: &v1.Event_ScenarioComplete{ScenarioComplete: &v1.ScenarioComplete{Scenario: "Checkout"}}})
	bad := event(&v1.Event{Kind: &v1.Event_StepFail{StepFail: &v1.StepFail{Step: "Pay"}}})
	var steps []*v1.WatchRunResponse
	for n := range 7 {
		steps = append(steps, event(&v1.Event{Kind: &v1.Event_StepPass{StepPass: &v1.StepPass{Step: fmt.Sprint(n)}}}))
	}
	afterSteps := func(messages ...*v1.WatchRunResponse) []*v1.WatchRunResponse {
		return slices.Concat(steps, messages)
	}
	for _, tc := range []struct {
		name    string
		updates []*v1.WatchRunResponse
		wantErr string
	}{
		{"result first", slices.Concat([]*v1.WatchRunResponse{passed, line}, steps, []*v1.WatchRunResponse{end}), ""},
		{"result last", afterSteps(line, end, passed), ""},
		{"missing completion", afterSteps(line, passed), "0 completions"},
		{"missing step", slices.Concat(steps[:6], []*v1.WatchRunResponse{line, end, passed}), "6 passed"},
		{"missing log", afterSteps(end, passed), "0 log lines"},
		{"failed step", afterSteps(bad, line, end, passed), "1 failed"},
		{"failed result", []*v1.WatchRunResponse{failed}, "RUN_STATUS_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := rpctest.New(t, func(s *connect.Server) {
				canaryguardv1connect.RegisterHistoryServiceHandler(s, checkoutHistory{updates: tc.updates})
			}, rpctest.WithMount(rpc.WebSocket()...))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := As(server.URL, server.Token(rpctest.User)).WatchCheckout(ctx, "run")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
