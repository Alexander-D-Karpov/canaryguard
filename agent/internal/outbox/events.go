package outbox

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/events"
	"go.akarpov.ru/canaryguard/common/rpc"
)

const (
	maxRecords = 200
	maxBytes   = 1 << 20
	sendLimit  = 20 * time.Second
)

type Events struct {
	box       *box
	http      *http.Client
	serverURL string
}

func OpenEvents(dataDir string, client *http.Client, serverURL string) (*Events, error) {
	b, err := openBox(filepath.Join(dataDir, "events"), "events", 0)
	if err != nil {
		return nil, err
	}
	return &Events{b, client, serverURL}, nil
}

func (e *Events) Close() error { return e.box.queue.Close() }

// Токен понадобится для доставки после перезапуска агента.
func (e *Events) Put(runID, token string, batch []*v1.Event) error {
	body, err := proto.Marshal(&v1.IngestRequest{Events: batch})
	if err != nil {
		return err
	}
	return e.box.queue.Push(fmt.Appendf(nil, "%s %s\n%s", runID, token, body))
}

func (e *Events) Drain(ctx context.Context, limit time.Duration) bool { return e.box.drain(ctx, limit) }

func (e *Events) Run(ctx context.Context) error {
	return e.box.run(ctx, maxRecords, maxBytes, e.deliver)
}

type group struct {
	run, token string
	events     []*v1.Event
}

// При группировке по запускам сохраняем порядок событий каждого запуска.
func (e *Events) deliver(ctx context.Context, records [][]byte) error {
	var groups []*group
	byToken := map[string]*group{}
	for _, raw := range records {
		head, body, ok := bytes.Cut(raw, []byte("\n"))
		run, token, ok2 := bytes.Cut(head, []byte(" "))
		req := new(v1.IngestRequest)
		if err := proto.Unmarshal(body, req); err != nil || !ok || !ok2 {
			slog.ErrorContext(ctx, "queue record is not readable, dropped", "err", err)
			continue
		}
		g := byToken[string(token)]
		if g == nil {
			g = &group{run: string(run), token: string(token)}
			byToken[g.token] = g
			groups = append(groups, g)
		}
		g.events = append(g.events, req.GetEvents()...)
	}
	for _, g := range groups {
		client := canaryguardv1connect.NewTelemetryServiceClient(rpc.External(e.http, e.serverURL, g.token))
		for _, part := range split(g.events) {
			if err := send(ctx, client, g.run, part); err != nil {
				return fmt.Errorf("run %s: %w", g.run, err)
			}
		}
	}
	return nil
}

func split(all []*v1.Event) [][]*v1.Event {
	var out [][]*v1.Event
	start, size := 0, 0
	for i, e := range all {
		n := proto.Size(e)
		if i > start && (i-start == events.Max || size+n > maxBytes) {
			out = append(out, all[start:i])
			start, size = i, 0
		}
		size += n
	}
	return append(out, all[start:])
}

func send(ctx context.Context, client canaryguardv1connect.TelemetryServiceClient, run string, part []*v1.Event) error {
	callCtx, cancel := context.WithTimeout(ctx, sendLimit)
	resp, err := client.Ingest(callCtx, &v1.IngestRequest{Events: part})
	cancel()
	for _, r := range resp.GetRejected() {
		slog.WarnContext(ctx, "platform rejected an event", "run", run, "reason", r.GetReason())
	}
	switch code := connect.CodeOf(err); {
	case err == nil:
		return nil
	case code == connect.CodeUnauthenticated, code == connect.CodePermissionDenied:
		// Токен запуска кончился: связи не было больше суток.
		slog.ErrorContext(ctx, "platform does not take the run token, events dropped", "run", run, "events", len(part), "err", err)
		return nil
	case code != connect.CodeInvalidArgument:
		return err
	case len(part) > 1:
		// В пачке есть негодное событие. Делим, пока не найдём его: из-за одного
		// не должны пропасть остальные.
		half := len(part) / 2
		if err := send(ctx, client, run, part[:half]); err != nil {
			return err
		}
		return send(ctx, client, run, part[half:])
	default:
		slog.ErrorContext(ctx, "platform refused an event, dropped", "run", run, "event", part[0].GetId(), "kind", fmt.Sprintf("%T", part[0].GetKind()), "err", err)
		return nil
	}
}
