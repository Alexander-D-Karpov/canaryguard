package ingest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/events"
	"go.akarpov.ru/canaryguard/common/queue"
)

type Server struct{ Queue *queue.Queue }

// Ingest кладёт события в очередь. Успешный ответ значит, что они уже на диске:
// дальше их не потеряет ни перезапуск, ни недоступный history.
func (s *Server) Ingest(ctx context.Context, req *v1.IngestRequest) (*v1.IngestResponse, error) {
	if n := len(req.GetEvents()); n == 0 || n > events.Max {
		return nil, fmt.Errorf("%d events in one request, want 1 to %d: %w", n, events.Max, errs.Invalid)
	}
	good, bad := events.Normalize(req.GetEvents(), time.Now())
	if len(good) > 0 {
		if err := Push(s.Queue, auth.From(ctx), good...); err != nil {
			if info, ok := connect.CallInfoForServerContext(ctx); ok && errors.Is(err, queue.ErrFull) {
				info.ResponseHeader().Set("Retry-After", events.RetryAfter)
			}
			return nil, err
		}
	}
	return &v1.IngestResponse{Accepted: int32(len(good)), Rejected: bad}, nil
}

// Push кладёт в очередь события запуска, на который выписан токен who. Одной
// записью: либо сохранятся все, либо ни одного.
func Push(q *queue.Queue, who auth.Principal, batch ...*v1.Event) error {
	record, err := proto.Marshal(&v1.RunEvents{
		RunId: who.RunID, ProjectId: who.Projects[0], ScenarioId: who.ScenarioID, Events: batch,
	})
	if err != nil {
		return err
	}
	return q.Push(record)
}
