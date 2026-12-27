package app

import (
	"context"
	"log/slog"
	"time"
)

// Every зовёт job сразу и потом раз в interval, пока не отменят ctx. Ошибка
// уходит в журнал и не останавливает остальные разы.
func Every(ctx context.Context, interval time.Duration, name string, job func(context.Context) error) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := job(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "periodic job failed", "job", name, "err", err)
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
