package forward

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/queue"
)

const (
	maxRecords = 1000
	maxBytes   = 8 << 20
	callLimit  = 30 * time.Second
)

// Forwarder один на очередь: порядок событий внутри запуска сохраняется.
type Forwarder struct {
	Queue   *queue.Queue
	History canaryguardv1connect.HistoryServiceClient
}

func (f *Forwarder) Run(ctx context.Context) error {
	pause := backoff.Backoff{Min: 200 * time.Millisecond, Max: 10 * time.Second}
	for {
		batch, err := f.Queue.Next(ctx, maxRecords, maxBytes)
		if err != nil {
			return err
		}
		if err := f.deliver(ctx, merge(ctx, batch.Records)); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.WarnContext(ctx, "history does not take events", "queued", f.Queue.Len(), "err", err)
			// Часть пачки могла уйти. Отправим её ещё раз целиком, повторы history
			// узнает по id.
			f.Queue.Retry()
			if err := pause.Wait(ctx); err != nil {
				return err
			}
			continue
		}
		pause.Reset()
		if err := f.Queue.Ack(batch); err != nil {
			return err
		}
	}
}

// merge склеивает записи одного запуска: в базу они лягут одной вставкой.
func merge(ctx context.Context, records [][]byte) []*v1.RunEvents {
	var out []*v1.RunEvents
	byRun := map[string]*v1.RunEvents{}
	for _, raw := range records {
		rec := new(v1.RunEvents)
		if err := proto.Unmarshal(raw, rec); err != nil {
			slog.ErrorContext(ctx, "queue record is not readable, dropped", "err", err)
			continue
		}
		if first := byRun[rec.GetRunId()]; first != nil {
			first.Events = append(first.Events, rec.GetEvents()...)
			continue
		}
		byRun[rec.GetRunId()] = rec
		out = append(out, rec)
	}
	return out
}

// deliver отправляет пачку. Если history отверг её как негодную, делит пополам,
// пока не найдёт виновное событие: из-за него не должны ждать остальные.
func (f *Forwarder) deliver(ctx context.Context, batches []*v1.RunEvents) error {
	if len(batches) == 0 {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	_, err := f.History.AppendEvents(callCtx, &v1.AppendEventsRequest{Batches: batches})
	if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument {
		return err
	}
	if len(batches) > 1 {
		half := len(batches) / 2
		if err := f.deliver(ctx, batches[:half]); err != nil {
			return err
		}
		return f.deliver(ctx, batches[half:])
	}
	b := batches[0]
	if len(b.GetEvents()) > 1 {
		half := len(b.GetEvents()) / 2
		if err := f.deliver(ctx, []*v1.RunEvents{part(b, b.GetEvents()[:half])}); err != nil {
			return err
		}
		return f.deliver(ctx, []*v1.RunEvents{part(b, b.GetEvents()[half:])})
	}
	dropped := ""
	for _, e := range b.GetEvents() {
		dropped = fmt.Sprintf("%s (%T)", e.GetId(), e.GetKind())
	}
	slog.ErrorContext(ctx, "history refused an event, dropped", "run", b.GetRunId(), "event", dropped, "err", err)
	return nil
}

func part(b *v1.RunEvents, events []*v1.Event) *v1.RunEvents {
	return &v1.RunEvents{RunId: b.GetRunId(), ProjectId: b.GetProjectId(), ScenarioId: b.GetScenarioId(), Events: events}
}

func (f *Forwarder) Report(ctx context.Context) error {
	if n := f.Queue.Len(); n > 0 {
		slog.InfoContext(ctx, "events are waiting for history", "queued", n)
	}
	return nil
}
