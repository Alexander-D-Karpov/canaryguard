package main

import (
	"context"
	"time"

	"github.com/caarlos0/env/v11"
	"golang.org/x/sync/errgroup"

	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/scheduler/internal/api"
	"go.akarpov.ru/canaryguard/scheduler/internal/dispatch"
	"go.akarpov.ru/canaryguard/scheduler/internal/run"
	"go.akarpov.ru/canaryguard/scheduler/internal/schedule"
	"go.akarpov.ru/canaryguard/scheduler/migrations"
)

type config struct {
	Addr         string `env:"ADDR" envDefault:":8080"`
	DatabaseURL  string `env:"DATABASE_URL,required"`
	PublicKey    string `env:"TOKEN_PUBLIC_KEY,required"`
	ServiceToken string `env:"SERVICE_TOKEN,required"`
	PrivateKey   string `env:"TOKEN_PRIVATE_KEY,required"`
	ControlURL   string `env:"CONTROL_URL,required"`
}

func main() { app.Main(serve) }

func serve(ctx context.Context) error {
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return err
	}
	tokens, err := auth.NewVerifier(cfg.PublicKey)
	if err != nil {
		return err
	}
	signer, err := auth.NewSigner(cfg.PrivateKey)
	if err != nil {
		return err
	}
	db, err := pg.Open(ctx, cfg.DatabaseURL, "scheduler", migrations.FS)
	if err != nil {
		return err
	}
	defer db.Close()

	control := rpc.Internal(cfg.ControlURL, cfg.ServiceToken)
	scenarios := canaryguardv1connect.NewScenarioServiceClient(control)
	runs := run.NewStore(db)
	schedules := schedule.NewStore(db, runs)

	server := rpc.NewServer(&auth.Authenticator{Tokens: tokens, Keys: auth.NewRemoteKeys(control), ServiceToken: cfg.ServiceToken})
	canaryguardv1connect.RegisterScheduleServiceHandler(server, &api.Schedules{Store: schedules, Scenarios: scenarios})
	canaryguardv1connect.RegisterRunServiceHandler(server, &api.Runs{Store: runs, Scenarios: scenarios})
	canaryguardv1connect.RegisterAgentServiceHandler(server, &api.Agents{Store: runs, Dispatcher: &dispatch.Dispatcher{
		Runs: runs, Schedules: schedules, Scenarios: scenarios, Signer: signer,
	}})
	mux := app.NewMux()
	if err := rpc.Mount(mux, server); err != nil {
		return err
	}

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return app.Every(ctx, time.Second, "tick", schedules.Tick) })
	g.Go(func() error { return app.Every(ctx, 5*time.Second, "expire", runs.Expire) })
	g.Go(func() error { return app.Every(ctx, time.Hour, "clean", runs.Clean) })
	g.Go(func() error { return app.Serve(ctx, cfg.Addr, mux) })
	return g.Wait()
}
