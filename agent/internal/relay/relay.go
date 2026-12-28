package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/events"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.truskovsky.ru/canaryguard/agent/internal/outbox"
)

const readLimit = 1 << 20

// Relay принимает то же, что и telemetry, и складывает на диск. Ответ значит,
// что данные уже не потеряются, даже если связи с платформой нет.
type Relay struct {
	Sessions *Sessions
	Events   *outbox.Events
	Files    *outbox.Files
}

func (r *Relay) Handler() (http.Handler, error) {
	a := &auth.Authenticator{Keys: r.Sessions}
	server := rpc.NewServer(a)
	canaryguardv1connect.RegisterTelemetryServiceHandler(server, r)
	mux := app.NewMux()
	if err := rpc.Mount(mux, server, connecthttp.WithReadMaxBytes(readLimit)); err != nil {
		return nil, err
	}
	mux.Handle("PUT /files/{name}", a.Require(auth.TelemetryWrite, http.HandlerFunc(r.putFile)))
	return mux, nil
}

func (r *Relay) Ingest(ctx context.Context, req *v1.IngestRequest) (*v1.IngestResponse, error) {
	session, err := r.Sessions.from(ctx)
	if err != nil {
		return nil, err
	}
	if n := len(req.GetEvents()); n == 0 || n > events.Max {
		return nil, fmt.Errorf("%d events in one request, want 1 to %d: %w", n, events.Max, errs.Invalid)
	}
	session.Touch()
	good, bad := events.Normalize(req.GetEvents(), time.Now())
	for _, e := range good {
		if f := e.GetStepFail(); f != nil {
			session.failed(f.GetStep(), f.GetError())
		}
	}
	if len(good) > 0 {
		if err := r.Events.Put(session.RunID, session.platformToken, good); err != nil {
			if info, ok := connect.CallInfoForServerContext(ctx); ok && errors.Is(err, errs.Exhausted) {
				info.ResponseHeader().Set("Retry-After", events.RetryAfter)
			}
			return nil, err
		}
	}
	return &v1.IngestResponse{Accepted: int32(len(good)), Rejected: bad}, nil
}

func (r *Relay) putFile(w http.ResponseWriter, req *http.Request) {
	session, err := r.Sessions.from(req.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	session.Touch()
	defer session.Touch()
	query := req.URL.Query()
	id, err := r.Files.Put(outbox.File{
		RunID: session.RunID, Token: session.platformToken, Name: req.PathValue("name"),
		Step: query.Get("step"), Milestone: query.Get("milestone"), Key: req.Header.Get("Idempotency-Key"),
	}, http.MaxBytesReader(w, req.Body, outbox.MaxFile))
	var tooBig *http.MaxBytesError
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
	case errors.As(err, &tooBig):
		http.Error(w, fmt.Sprintf("file is larger than %d MB", outbox.MaxFile>>20), http.StatusRequestEntityTooLarge)
	case errors.Is(err, errs.Invalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, errs.Exhausted):
		w.Header().Set("Retry-After", events.RetryAfter)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case req.Context().Err() != nil: // тест ушёл, отвечать некому
	default:
		slog.ErrorContext(req.Context(), "save file", "run", session.RunID, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
