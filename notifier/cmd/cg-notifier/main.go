package main

import (
	"context"
	"time"

	"github.com/caarlos0/env/v11"
	"golang.org/x/sync/errgroup"

	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/finished"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/seal"
	"go.akarpov.ru/canaryguard/common/wake"
	"go.akarpov.ru/canaryguard/notifier/internal/alert"
	"go.akarpov.ru/canaryguard/notifier/internal/api"
	"go.akarpov.ru/canaryguard/notifier/internal/channel"
	"go.akarpov.ru/canaryguard/notifier/internal/delivery"
	"go.akarpov.ru/canaryguard/notifier/internal/send"
	"go.akarpov.ru/canaryguard/notifier/migrations"
)

type config struct {
	Addr         string `env:"ADDR" envDefault:":8080"`
	DatabaseURL  string `env:"DATABASE_URL,required"`
	PublicKey    string `env:"TOKEN_PUBLIC_KEY,required"`
	ServiceToken string `env:"SERVICE_TOKEN,required"`
	SealKey      string `env:"SEAL_KEY,required"`
	ControlURL   string `env:"CONTROL_URL,required"`
	SchedulerURL string `env:"SCHEDULER_URL,required"`
	PublicURL    string `env:"PUBLIC_URL,required"`
	// Свой адрес нужен там, где api.telegram.org недоступен.
	TelegramURL string `env:"TELEGRAM_API_URL" envDefault:"https://api.telegram.org"`
	// Разрешить получателей во внутренней сети. Только для тестового стенда.
	AllowPrivateTargets bool `env:"ALLOW_PRIVATE_TARGETS" envDefault:"false"`
	Parallel            int  `env:"PARALLEL_DELIVERIES" envDefault:"4"`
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
	box, err := seal.New(cfg.SealKey)
	if err != nil {
		return err
	}
	db, err := pg.Open(ctx, cfg.DatabaseURL, "notifier", migrations.FS)
	if err != nil {
		return err
	}
	defer db.Close()

	control := rpc.Internal(cfg.ControlURL, cfg.ServiceToken)
	created := new(wake.Signal)
	channels, deliveries := channel.NewStore(db, box), delivery.NewStore(db)
	sender := send.New(cfg.PublicURL, cfg.TelegramURL, cfg.AllowPrivateTargets)
	worker := &delivery.Worker{
		Store: deliveries, Channels: channels, Scenarios: canaryguardv1connect.NewScenarioServiceClient(control),
		Send: sender.Send, Created: created, Pauses: delivery.Pauses, Parallel: max(cfg.Parallel, 1),
	}
	server := rpc.NewServer(&auth.Authenticator{Tokens: tokens, Keys: auth.NewRemoteKeys(control), ServiceToken: cfg.ServiceToken})
	canaryguardv1connect.RegisterChannelServiceHandler(server, &api.Server{Channels: channels, Deliveries: deliveries, Send: sender.Send})
	mux := app.NewMux()
	if err := rpc.Mount(mux, server); err != nil {
		return err
	}

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return finished.Follow(ctx, rpc.Internal(cfg.SchedulerURL, cfg.ServiceToken), alert.NewStore(db, created))
	})
	g.Go(func() error { return worker.Run(ctx) })
	g.Go(func() error { return app.Every(ctx, time.Hour, "clean deliveries", deliveries.Clean) })
	g.Go(func() error { return app.Serve(ctx, cfg.Addr, mux) })
	return g.Wait()
}
