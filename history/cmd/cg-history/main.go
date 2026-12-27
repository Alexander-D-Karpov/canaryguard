package main

import (
	"context"
	"time"

	"connectrpc.com/connect/v2/connecthttp"
	"github.com/caarlos0/env/v11"
	"golang.org/x/sync/errgroup"

	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/finished"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/history/internal/api"
	"go.akarpov.ru/canaryguard/history/internal/event"
	"go.akarpov.ru/canaryguard/history/internal/live"
	"go.akarpov.ru/canaryguard/history/internal/result"
	"go.akarpov.ru/canaryguard/history/internal/stats"
	"go.akarpov.ru/canaryguard/history/migrations"
)

// telemetry шлёт события пачками до 8 МБ.
const readLimit = 16 << 20

type config struct {
	Addr         string `env:"ADDR" envDefault:":8080"`
	DatabaseURL  string `env:"DATABASE_URL,required"`
	PublicKey    string `env:"TOKEN_PUBLIC_KEY,required"`
	ServiceToken string `env:"SERVICE_TOKEN,required"`
	ControlURL   string `env:"CONTROL_URL,required"`
	SchedulerURL string `env:"SCHEDULER_URL,required"`
}

func main() { app.Main(run) }

func run(ctx context.Context) error {
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return err
	}
	tokens, err := auth.NewVerifier(cfg.PublicKey)
	if err != nil {
		return err
	}
	db, err := pg.Open(ctx, cfg.DatabaseURL, "history", migrations.FS)
	if err != nil {
		return err
	}
	defer db.Close()

	hub := live.NewHub()
	events, results := event.NewStore(db, hub), result.NewStore(db, hub)
	server := rpc.NewServer(&auth.Authenticator{
		Tokens: tokens, Keys: auth.NewRemoteKeys(rpc.Internal(cfg.ControlURL, cfg.ServiceToken)), ServiceToken: cfg.ServiceToken,
	})
	canaryguardv1connect.RegisterHistoryServiceHandler(server, &api.Server{
		Events: events, Results: results, Stats: stats.NewStore(db), Hub: hub, Timing: api.DefaultTiming,
	})
	mux := app.NewMux()
	if err := rpc.Mount(mux, server, append(rpc.WebSocket(), connecthttp.WithReadMaxBytes(readLimit))...); err != nil {
		return err
	}

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return finished.Follow(ctx, rpc.Internal(cfg.SchedulerURL, cfg.ServiceToken), results) })
	g.Go(func() error { return app.Every(ctx, time.Hour, "clean events", events.Clean) })
	g.Go(func() error { return app.Every(ctx, time.Hour, "clean results", results.Clean) })
	g.Go(func() error { return app.Serve(ctx, cfg.Addr, mux) })
	return g.Wait()
}
