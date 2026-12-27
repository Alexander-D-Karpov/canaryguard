// Package backoff делает паузы между повторами: каждая вдвое длиннее прошлой,
// со случайным разбросом, чтобы клиенты не приходили все разом.
package backoff

import (
	"context"
	"math/rand/v2"
	"time"
)

// Backoff начинает с Min и растёт до Max. Не для одновременного использования.
type Backoff struct {
	Min, Max time.Duration

	next time.Duration
}

// Next возвращает очередную паузу: от половины до целой расчётной.
func (b *Backoff) Next() time.Duration {
	b.next = min(max(b.next*2, b.Min), b.Max)
	return b.next/2 + rand.N(b.next/2+1)
}

func (b *Backoff) Wait(ctx context.Context) error { return Sleep(ctx, b.Next()) }

// Reset возвращает паузу к Min. Зовите после успеха.
func (b *Backoff) Reset() { b.next = 0 }

func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
