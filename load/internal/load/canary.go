package load

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/backoff"
	"go.akarpov.ru/canaryguard/common/rpc"
)

const (
	// Как в SDK: пачка уходит раз в полсекунды.
	sendEvery = 500 * time.Millisecond
	callLimit = 30 * time.Second
	stepEvery = 20 // событий на один шаг
)

type canary struct {
	client  canaryguardv1connect.TelemetryServiceClient
	random  *rand.Rand
	perSend float64
	latency *samples
	busy    *atomic.Int64 // ответов 429 и 503

	sent int // события, на которые сервер ответил успехом
	next int
	debt float64
}

func newCanary(httpClient *http.Client, url string, c Canary, rate float64, random *rand.Rand, latency *samples, busy *atomic.Int64) *canary {
	return &canary{
		client: canaryguardv1connect.NewTelemetryServiceClient(rpc.External(httpClient, url, c.Token)),
		random: random, perSend: rate * sendEvery.Seconds(), latency: latency, busy: busy,
	}
}

// run шлёт, пока не наступит end. Время следующей пачки не зависит от того,
// сколько отвечали на прошлую: медленный сервер не должен получать поблажку.
func (c *canary) run(ctx context.Context, began, end time.Time) error {
	at := began.Add(time.Duration(c.random.Int64N(int64(sendEvery))))
	for ; at.Before(end); at = at.Add(sendEvery) {
		if err := backoff.Sleep(ctx, time.Until(at)); err != nil {
			return err
		}
		c.debt += c.perSend
		n := int(c.debt)
		c.debt -= float64(n)
		if n == 0 {
			continue
		}
		if err := c.send(ctx, c.batch(n)); err != nil {
			return err
		}
	}
	return nil
}

func (c *canary) batch(n int) []*v1.Event {
	out := make([]*v1.Event, n)
	for i := range out {
		out[i] = c.event(c.next)
		c.next++
	}
	return out
}

func (c *canary) event(n int) *v1.Event {
	e := &v1.Event{Id: eventID(n), Time: timestamppb.Now()}
	step := fmt.Sprintf("Step %d", n/stepEvery%50)
	switch n % stepEvery {
	case 0:
		e.Kind = &v1.Event_StepStart{StepStart: &v1.StepStart{Step: step, Milestone: "Load"}}
	case stepEvery - 1:
		e.Kind = &v1.Event_StepPass{StepPass: &v1.StepPass{Step: step, Milestone: "Load", DurationMs: int32(c.random.IntN(3000))}}
	default:
		e.Kind = &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Step: step, Milestone: "Load", Level: v1.LogLevel_LOG_LEVEL_INFO, Text: c.line(n)}}
	}
	return e
}

func (c *canary) line(n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%06d GET /api/products?page=%d 200 %dms", n, c.random.IntN(100), c.random.IntN(900))
	for size := 80 + c.random.IntN(170); b.Len() < size; {
		fmt.Fprintf(&b, " item-%x", c.random.Uint32())
	}
	return b.String()
}

func eventID(n int) string { return fmt.Sprint("load-", n) }

// send повторяет пачку, пока её не примут. Отказ, который повтором не исправить,
// это ошибка теста.
func (c *canary) send(ctx context.Context, batch []*v1.Event) error {
	pause := backoff.Backoff{Min: 200 * time.Millisecond, Max: 5 * time.Second}
	for {
		asked := time.Now()
		callCtx, cancel := context.WithTimeout(ctx, callLimit)
		resp, err := c.client.Ingest(callCtx, &v1.IngestRequest{Events: batch})
		cancel()
		if err == nil {
			c.latency.add(time.Since(asked))
			if len(resp.GetRejected()) > 0 {
				return fmt.Errorf("event was rejected: %s", resp.GetRejected()[0].GetReason())
			}
			c.sent += len(batch)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch connect.CodeOf(err) {
		case connect.CodeResourceExhausted, connect.CodeUnavailable:
			c.busy.Add(1)
		case connect.CodeUnauthenticated, connect.CodePermissionDenied, connect.CodeInvalidArgument:
			return fmt.Errorf("ingest: %w", err)
		default:
			c.latency.fail()
		}
		if err := pause.Wait(ctx); err != nil {
			return err
		}
	}
}
