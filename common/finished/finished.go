// Package finished читает поток завершённых запусков из scheduler.
package finished

import (
	"context"
	"log/slog"
	"time"

	"connectrpc.com/connect/v2"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/backoff"
)

type Reader interface {
	Position(ctx context.Context) (int64, error)
	// Apply обрабатывает запись и запоминает её номер одной транзакцией. Одна и
	// та же запись может прийти дважды.
	Apply(ctx context.Context, position int64, run *v1.Run) error
}

// Follow читает поток, пока не отменят ctx. После обрыва или ошибки r
// подключается снова с последней запомненной позиции.
func Follow(ctx context.Context, scheduler *connect.Client, r Reader) error {
	client := canaryguardv1connect.NewRunServiceClient(scheduler)
	pause := backoff.Backoff{Min: 200 * time.Millisecond, Max: 30 * time.Second}
	for {
		err := read(ctx, client, r, pause.Reset)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.WarnContext(ctx, "finished runs: reconnecting", "err", err)
		if err := pause.Wait(ctx); err != nil {
			return err
		}
	}
}

func read(ctx context.Context, client canaryguardv1connect.RunServiceClient, r Reader, progress func()) error {
	after, err := r.Position(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.WatchFinished(ctx, &v1.WatchFinishedRequest{After: after})
	if err != nil {
		return err
	}
	for {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		if err := r.Apply(ctx, msg.GetPosition(), msg.GetRun()); err != nil {
			return err
		}
		progress()
	}
}
