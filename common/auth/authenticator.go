package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/errs"
)

const SessionCookie = "cg_session"

type Authenticator struct {
	Tokens *Verifier
	Keys   KeyVerifier
	// Общий для сервисов секрет SERVICE_TOKEN. Пустым не пропускает никого.
	ServiceToken string
}

func (a *Authenticator) Authenticate(ctx context.Context, header func(string) string) (Principal, error) {
	credential, err := credentialFrom(header)
	if err != nil {
		return Principal{}, err
	}
	switch {
	case a.ServiceToken != "" && subtle.ConstantTimeCompare([]byte(credential), []byte(a.ServiceToken)) == 1:
		return Principal{Kind: Service, ID: "service"}, nil
	case strings.HasPrefix(credential, KeyPrefix):
		return a.Keys.VerifyKey(ctx, credential)
	default:
		return a.Tokens.Verify(credential)
	}
}

// Interceptor пускает к методу того, у кого есть право из опции scope, и
// кладёт его в контекст. Срабатывает до разбора тела запроса.
func (a *Authenticator) Interceptor(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		scope, err := MethodScope(spec)
		if err != nil {
			return err
		}
		if scope == Public {
			return next(ctx, spec, stream)
		}
		info, ok := connect.CallInfoForServerContext(ctx)
		if !ok {
			return errors.New("call info is missing")
		}
		ctx, err = a.authorize(ctx, scope, info.RequestHeader().Get)
		if err != nil {
			return err
		}
		return next(ctx, spec, stream)
	}
}

func (a *Authenticator) Require(scope Scope, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, err := a.authorize(r.Context(), scope, r.Header.Get)
		switch {
		case errors.Is(err, errs.Unauthenticated):
			http.Error(w, err.Error(), http.StatusUnauthorized)
		case errors.Is(err, errs.Denied):
			http.Error(w, err.Error(), http.StatusForbidden)
		case err != nil:
			http.Error(w, "auth is unavailable", http.StatusServiceUnavailable)
		default:
			next.ServeHTTP(w, r.WithContext(ctx))
		}
	})
}

func (a *Authenticator) authorize(ctx context.Context, scope Scope, header func(string) string) (context.Context, error) {
	p, err := a.Authenticate(ctx, header)
	if err != nil {
		return nil, err
	}
	if !p.Can(scope) {
		return nil, fmt.Errorf("scope %s is required: %w", scope, errs.Denied)
	}
	return With(ctx, p), nil
}

func MethodScope(spec connect.Spec) (Scope, error) {
	method, ok := spec.Schema.(protoreflect.MethodDescriptor)
	if !ok {
		return "", fmt.Errorf("%s: no method descriptor", spec.Procedure)
	}
	raw, _ := proto.GetExtension(method.Options(), v1.E_Scope).(string)
	if s := Scope(raw); known(s) {
		return s, nil
	}
	return "", fmt.Errorf("%s: scope %q is not known", spec.Procedure, raw)
}

func credentialFrom(header func(string) string) (string, error) {
	if h := header("Authorization"); h != "" {
		token, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || token == "" {
			return "", fmt.Errorf("authorization header must be a bearer token: %w", errs.Unauthenticated)
		}
		return token, nil
	}
	cookies, err := http.ParseCookie(header("Cookie"))
	if err == nil {
		for _, c := range cookies {
			if c.Name == SessionCookie && c.Value != "" {
				return c.Value, nil
			}
		}
	}
	return "", fmt.Errorf("credentials are missing: %w", errs.Unauthenticated)
}
