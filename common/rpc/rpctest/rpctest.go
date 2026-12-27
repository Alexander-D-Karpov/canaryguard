// Package rpctest запускает HTTP-сервер с теми же проверками прав, что и в сервисах.
package rpctest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/rpc"
)

func init() {
	// Отказы в тестах ожидаемы, их журнал только мешает читать вывод.
	if os.Getenv("TEST_LOG") == "" {
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}
}

const ServiceToken = "test-service-token"

type Server struct {
	URL                   string
	Auth                  *auth.Authenticator
	Signer                *auth.Signer
	PublicKey, PrivateKey string

	t testing.TB
}

type Option func(*options)

type options struct {
	keys   auth.KeyVerifier
	routes func(*Server, *http.ServeMux)
	mount  []connecthttp.Option
}

// WithKeys проверяет API-ключи через keys. По умолчанию не подходит ни один.
func WithKeys(keys auth.KeyVerifier) Option { return func(o *options) { o.keys = keys } }

func WithRoutes(add func(*Server, *http.ServeMux)) Option {
	return func(o *options) { o.routes = add }
}

func WithMount(opts ...connecthttp.Option) Option { return func(o *options) { o.mount = opts } }

type noKeys struct{}

func (noKeys) VerifyKey(context.Context, string) (auth.Principal, error) {
	return auth.Principal{}, errs.Unauthenticated
}

// New запускает сервер с обработчиками, которые зарегистрирует register, и
// останавливает его после теста.
func New(t testing.TB, register func(*connect.Server), opts ...Option) *Server {
	t.Helper()
	o := options{keys: noKeys{}}
	for _, opt := range opts {
		opt(&o)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		t:          t,
		PublicKey:  base64.StdEncoding.EncodeToString(public),
		PrivateKey: base64.StdEncoding.EncodeToString(private.Seed()),
	}
	if s.Signer, err = auth.NewSigner(s.PrivateKey); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewVerifier(s.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	s.Auth = &auth.Authenticator{Tokens: tokens, Keys: o.keys, ServiceToken: ServiceToken}

	server := rpc.NewServer(s.Auth)
	register(server)
	mux := app.NewMux()
	if err := rpc.Mount(mux, server, o.mount...); err != nil {
		t.Fatal(err)
	}
	if o.routes != nil {
		o.routes(s, mux)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.URL = "http://" + ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.ServeListener(ctx, ln, mux) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	})
	return s
}

func (s *Server) Token(p auth.Principal) string {
	s.t.Helper()
	token, err := s.Signer.Sign(p, time.Hour)
	if err != nil {
		s.t.Fatal(err)
	}
	return token
}

func (s *Server) As(p auth.Principal, opts ...connecthttp.Option) *connect.Client {
	return s.With(s.Token(p), opts...)
}

func (s *Server) With(credential string, opts ...connecthttp.Option) *connect.Client {
	return rpc.External(http.DefaultClient, s.URL, credential, opts...)
}

func (s *Server) Service() *connect.Client { return rpc.Internal(s.URL, ServiceToken) }

var User = auth.Principal{Kind: auth.User, ID: "admin", Name: "admin"}

// Key возвращает API-ключ с правами на projects. Без проектов это любой проект.
func Key(id string, projects []string, scopes ...auth.Scope) auth.Principal {
	return auth.Principal{Kind: auth.Key, ID: id, Projects: projects, Scopes: scopes}
}

func WantCode(t testing.TB, err error, want connect.Code) {
	t.Helper()
	if got := connect.CodeOf(err); err == nil || got != want {
		t.Fatalf("err = %v, want %v", err, want)
	}
}
