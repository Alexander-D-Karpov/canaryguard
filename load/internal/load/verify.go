package load

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/rpc"
)

type Stored struct {
	Missing int // приняты, но потеряны
	Extra   int // пришли дважды или не те
	Swapped int // не по порядку
}

func (s *Stored) add(o Stored) {
	s.Missing, s.Extra, s.Swapped = s.Missing+o.Missing, s.Extra+o.Extra, s.Swapped+o.Swapped
}

// verify читает всю историю запуска и сверяет её с отправленным: каждое событие
// ровно один раз и по порядку. Ждёт, пока приходят новые, но не дольше quiet
// без движения.
func verify(ctx context.Context, cfg Config, run string, sent int, quiet time.Duration) (Stored, error) {
	client := canaryguardv1connect.NewHistoryServiceClient(rpc.External(cfg.HTTP, cfg.URL, cfg.Key, connecthttp.WithWebSocket()))
	seen := make([]bool, sent)
	var out Stored
	left, last, after := sent, -1, int64(0)
	for failures := 0; left > 0; {
		news, err := func() (news bool, err error) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			watchdog := time.AfterFunc(quiet, cancel)
			defer watchdog.Stop()
			stream, err := client.WatchRun(ctx)
			if err != nil {
				return false, err
			}
			if err := errors.Join(stream.Send(&v1.WatchRunRequest{RunId: run, After: after}), stream.CloseSend()); err != nil {
				return false, err
			}
			for left > 0 {
				msg, err := stream.Receive()
				if err != nil {
					return news, err
				}
				e := msg.GetEvent()
				if e == nil {
					continue
				}
				watchdog.Reset(quiet)
				news, after = true, e.GetPosition()
				number, ok := strings.CutPrefix(e.GetEvent().GetId(), "load-")
				n, err := strconv.Atoi(number)
				if !ok || err != nil || n < 0 || n >= sent || seen[n] {
					out.Extra++
					continue
				}
				if n < last {
					out.Swapped++
				}
				seen[n], last = true, n
				left--
			}
			return news, nil
		}()
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		switch connect.CodeOf(err) {
		case connect.CodeUnauthenticated, connect.CodePermissionDenied:
			return out, fmt.Errorf("read history: %w", err)
		case connect.CodeCanceled, connect.CodeDeadlineExceeded:
			if !news { // quiet прошёл, а ничего не пришло
				out.Missing = left
				return out, nil
			}
		}
		if failures++; failures > 20 {
			return out, fmt.Errorf("read history of run %s: %w", run, err)
		}
	}
	return out, nil
}
