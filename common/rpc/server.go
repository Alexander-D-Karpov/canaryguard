// Package rpc настраивает авторизацию и преобразование ошибок для серверов и клиентов Connect.
package rpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
)

const defaultReadLimit = 2 << 20

func NewServer(a *auth.Authenticator) *connect.Server {
	return connect.NewServer(logCalls, translateErrors, a.Interceptor)
}

// Mount подключает сервер к mux. Возвращает ошибку, если у какого-то метода
// в proto нет известной опции scope: такой сервис запускать нельзя.
//
// Тело запроса ограничено 2 МБ, другой предел задаёт
// connecthttp.WithReadMaxBytes. Слишком большой запрос получает
// invalid_argument (400), а не resource_exhausted (429): 429 всегда значит
// «повторите позже».
func Mount(mux connecthttp.ServeMux, s *connect.Server, opts ...connecthttp.Option) error {
	for spec := range s.Specs() {
		if _, err := auth.MethodScope(spec); err != nil {
			return err
		}
	}
	opts = append([]connecthttp.Option{connecthttp.WithReadMaxBytes(defaultReadLimit)}, opts...)
	connecthttp.Mount(mux, s, opts...)
	return nil
}

func logCalls(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) (err error) {
		start := time.Now()
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "panic", "method", spec.Procedure, "panic", r, "stack", string(debug.Stack()))
				err = connect.NewError(connect.CodeInternal, "internal error")
			}
			logCall(ctx, spec.Procedure, time.Since(start), err)
		}()
		return next(ctx, spec, stream)
	}
}

func logCall(ctx context.Context, method string, took time.Duration, err error) {
	level := slog.LevelDebug
	switch code := connect.CodeOf(err); {
	case err == nil, ctx.Err() != nil:
	case code == connect.CodeInternal, code == connect.CodeUnknown, code == connect.CodeUnavailable:
		level = slog.LevelError
		// Клиент увидит только «internal error», а здесь нужна настоящая причина.
		if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
	default:
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, "rpc", "method", method, "took", took, "err", err)
}

// WebSocket включает WebSocket для двусторонних методов. Браузер узнаём по
// cookie, она приходит с рукопожатием. Остальные клиенты присылают
// Authorization первым сообщением. Чужие страницы отсекает проверка Origin.
func WebSocket() []connecthttp.Option {
	return []connecthttp.Option{
		connecthttp.WithWebSocket(),
		connecthttp.WithWebSocketAllowedHeaders("Authorization"),
	}
}

func translateErrors(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		return toConnect(next(ctx, spec, stream))
	}
}

var codes = []struct {
	kind errs.Kind
	code connect.Code
}{
	{errs.Invalid, connect.CodeInvalidArgument},
	{errs.NotFound, connect.CodeNotFound},
	{errs.Conflict, connect.CodeAlreadyExists},
	{errs.Denied, connect.CodePermissionDenied},
	{errs.Unauthenticated, connect.CodeUnauthenticated},
	{errs.Exhausted, connect.CodeResourceExhausted},
	{errs.Unavailable, connect.CodeUnavailable},
}

func toConnect(err error) error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*connect.Error](err); ok && !e.IsRemote() {
		// Свои ошибки мы описываем через errs, значит этот код поставила
		// библиотека: сообщение больше предела. Код тот же, что у полной очереди,
		// и клиент повторял бы безнадёжный запрос вечно.
		if e.Code() == connect.CodeResourceExhausted {
			return connect.NewError(connect.CodeInvalidArgument, "request is too large: "+e.Message()).WithCause(err)
		}
		return err
	}
	for _, c := range codes {
		if errors.Is(err, c.kind) {
			// Вид ошибки уже сказан кодом, в тексте для человека он лишний.
			return connect.NewError(c.code, strings.TrimSuffix(err.Error(), ": "+c.kind.Error())).WithCause(err)
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, "canceled").WithCause(err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, "deadline exceeded").WithCause(err)
	}
	return connect.NewError(connect.CodeInternal, "internal error").WithCause(fmt.Errorf("unexpected: %w", err))
}
