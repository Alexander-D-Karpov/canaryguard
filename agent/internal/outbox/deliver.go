// Package outbox хранит события, итоги и файлы в отдельных очередях, чтобы файлы не задерживали итоги.
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/queue"
	"go.akarpov.ru/canaryguard/common/wake"
)

type box struct {
	queue *queue.Queue
	name  string

	mu   sync.Mutex
	sent uint64
	went wake.Signal
}

func openBox(dir, name string, limit int64) (*box, error) {
	q, err := queue.Open(dir, queue.Options{Limit: limit})
	if err != nil {
		return nil, err
	}
	return &box{queue: q, name: name}, nil
}

// После ошибки повторяем всю пачку. Получатель обрабатывает дубликаты.
func (b *box) run(ctx context.Context, count int, size int64, deliver func(context.Context, [][]byte) error) error {
	pause := backoff.Backoff{Min: 500 * time.Millisecond, Max: 15 * time.Second}
	offline := false
	for {
		batch, err := b.queue.Next(ctx, count, size)
		if err != nil {
			return err
		}
		if err := deliver(ctx, batch.Records); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !offline {
				slog.WarnContext(ctx, "platform does not answer, will keep trying", "what", b.name, "queued", b.queue.Len(), "err", err)
			}
			offline = true
			b.queue.Retry()
			if err := pause.Wait(ctx); err != nil {
				return err
			}
			continue
		}
		if offline {
			slog.InfoContext(ctx, "platform answers again", "what", b.name, "queued", b.queue.Len())
		}
		offline = false
		pause.Reset()
		b.mu.Lock()
		err = b.queue.Ack(batch)
		b.sent += uint64(len(batch.Records))
		b.mu.Unlock()
		if err != nil {
			return err
		}
		b.went.Notify()
	}
}

func (b *box) drain(ctx context.Context, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	b.mu.Lock()
	target := b.sent + uint64(b.queue.Len())
	b.mu.Unlock()
	for {
		went := b.went.Changed()
		b.mu.Lock()
		done := b.sent >= target
		b.mu.Unlock()
		if done {
			return true
		}
		select {
		case <-went:
		case <-ctx.Done():
			return false
		}
	}
}

func temporary(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch connect.CodeOf(err) {
	case connect.CodeInvalidArgument, connect.CodeNotFound, connect.CodeAlreadyExists,
		connect.CodePermissionDenied, connect.CodeFailedPrecondition:
		return false
	default:
		return true
	}
}
