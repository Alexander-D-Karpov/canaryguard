package outbox

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
)

const (
	eventsFirst   = 5 * time.Second
	completeLimit = 10 * time.Second
	resultsLimit  = 64 << 20
)

type Results struct {
	box    *box
	events *Events
	agents canaryguardv1connect.AgentServiceClient
}

func OpenResults(dataDir string, events *Events, agents canaryguardv1connect.AgentServiceClient) (*Results, error) {
	b, err := openBox(filepath.Join(dataDir, "results"), "results", resultsLimit)
	if err != nil {
		return nil, err
	}
	return &Results{b, events, agents}, nil
}

func (r *Results) Close() error { return r.box.queue.Close() }

func (r *Results) Put(result *v1.CompleteJobRequest) error {
	raw, err := proto.Marshal(result)
	if err != nil {
		return err
	}
	return r.box.queue.Push(raw)
}

func (r *Results) Drain(ctx context.Context, limit time.Duration) bool {
	return r.box.drain(ctx, limit)
}

func (r *Results) Run(ctx context.Context) error {
	return r.box.run(ctx, 1, 0, func(ctx context.Context, records [][]byte) error {
		result := new(v1.CompleteJobRequest)
		if err := proto.Unmarshal(records[0], result); err != nil {
			slog.ErrorContext(ctx, "queue record is not readable, dropped", "err", err)
			return nil
		}
		// Даём шагам время дойти первыми, но сбой телеметрии не должен задержать итог.
		r.events.Drain(ctx, eventsFirst)
		callCtx, cancel := context.WithTimeout(ctx, completeLimit)
		defer cancel()
		_, err := r.agents.CompleteJob(callCtx, result)
		if err != nil && !temporary(err) {
			slog.ErrorContext(ctx, "platform refused a result, dropped", "run", result.GetRunId(), "outcome", result.GetOutcome(), "err", err)
			return nil
		}
		return err
	})
}
