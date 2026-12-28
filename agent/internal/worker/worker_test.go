package worker

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"go.akarpov.ru/canaryguard/agent/internal/docker"
	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/rpc/rpctest"
)

type platform struct {
	canaryguardv1connect.UnimplementedAgentServiceHandler
	mu      sync.Mutex
	jobs    []string
	fail    int
	renewed map[string]int
}

func (p *platform) AcquireJob(ctx context.Context, _ *v1.AcquireJobRequest) (*v1.AcquireJobResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail > 0 {
		p.fail--
		return nil, errors.New("broken")
	}
	if len(p.jobs) == 0 {
		return &v1.AcquireJobResponse{}, nil
	}
	job := &v1.Job{RunId: p.jobs[0]}
	p.jobs = p.jobs[1:]
	return &v1.AcquireJobResponse{Job: job}, nil
}

func (p *platform) RenewJob(_ context.Context, req *v1.RenewJobRequest) (*v1.RenewJobResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.renewed[req.GetRunId()]++
	return nil, errors.New("renew fails, the run must go on")
}

type key struct{}

func (key) VerifyKey(context.Context, string) (auth.Principal, error) {
	return rpctest.Key("a", nil, auth.JobsExecute), nil
}

func TestSlotsWorkTogetherAndKeepTheLease(t *testing.T) {
	p := &platform{jobs: []string{"a", "b", "c", "d"}, fail: 1, renewed: map[string]int{}}
	srv := rpctest.New(t, func(s *connect.Server) { canaryguardv1connect.RegisterAgentServiceHandler(s, p) }, rpctest.WithKeys(key{}))
	var mu sync.Mutex
	now, most := 0, 0
	var done []string
	ctx, cancel := context.WithCancel(t.Context())
	w := &Workers{
		Agents: canaryguardv1connect.NewAgentServiceClient(srv.With("cg_x")), Agent: "a", Pool: "cloud", Slots: 2, RenewEvery: 20 * time.Millisecond,
		Run: func(_ context.Context, job *v1.Job) *v1.CompleteJobRequest {
			mu.Lock()
			now++
			most = max(most, now)
			mu.Unlock()
			time.Sleep(600 * time.Millisecond)
			mu.Lock()
			now--
			mu.Unlock()
			return &v1.CompleteJobRequest{RunId: job.GetRunId()}
		},
		Done: func(r *v1.CompleteJobRequest) error {
			mu.Lock()
			defer mu.Unlock()
			if done = append(done, r.GetRunId()); len(done) == 4 {
				cancel()
			}
			return nil
		},
	}
	w.Work(ctx)
	slices.Sort(done)
	if !slices.Equal(done, []string{"a", "b", "c", "d"}) || most != 2 {
		t.Fatalf("done %v, at most %d at once", done, most)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, run := range done {
		if p.renewed[run] < 3 {
			t.Errorf("run %s was renewed %d times", run, p.renewed[run])
		}
	}
}

type leftovers struct{ removed []string }

func (l *leftovers) Leftovers(context.Context) ([]docker.Leftover, error) {
	return []docker.Leftover{{ID: "c1", RunID: "r1"}, {ID: "c2", RunID: "r2"}}, nil
}
func (l *leftovers) Remove(_ context.Context, id string) error {
	l.removed = append(l.removed, id)
	return nil
}

func TestCleanReportsOldContainers(t *testing.T) {
	l := &leftovers{}
	var reported []string
	err := Clean(t.Context(), l, func(r *v1.CompleteJobRequest) error {
		if r.GetOutcome() != v1.Outcome_OUTCOME_AGENT_STOPPED {
			t.Errorf("outcome %v", r.GetOutcome())
		}
		reported = append(reported, r.GetRunId())
		return nil
	})
	if err != nil || !slices.Equal(l.removed, []string{"c1", "c2"}) || !slices.Equal(reported, []string{"r1", "r2"}) {
		t.Fatalf("removed %v, reported %v, %v", l.removed, reported, err)
	}
}
