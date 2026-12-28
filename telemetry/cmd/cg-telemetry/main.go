package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/caarlos0/env/v11"
	"golang.org/x/sync/errgroup"

	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/queue"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/telemetry/internal/files"
	"go.akarpov.ru/canaryguard/telemetry/internal/forward"
	"go.akarpov.ru/canaryguard/telemetry/internal/ingest"
)

type config struct {
	Addr         string `env:"ADDR" envDefault:":8080"`
	PublicKey    string `env:"TOKEN_PUBLIC_KEY,required"`
	ServiceToken string `env:"SERVICE_TOKEN,required"`
	DataDir      string `env:"DATA_DIR" envDefault:"/data"`
	ControlURL   string `env:"CONTROL_URL,required"`
	HistoryURL   string `env:"HISTORY_URL,required"`
	QueueLimitMB int64  `env:"QUEUE_LIMIT_MB" envDefault:"1024"`
	S3Endpoint   string `env:"S3_ENDPOINT,required"`
	S3Bucket     string `env:"S3_BUCKET" envDefault:"canaryguard"`
	S3AccessKey  string `env:"S3_ACCESS_KEY,required"`
	S3SecretKey  string `env:"S3_SECRET_KEY,required"`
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
	events, err := queue.Open(filepath.Join(cfg.DataDir, "events"), queue.Options{Limit: cfg.QueueLimitMB << 20})
	if err != nil {
		return err
	}
	defer events.Close()
	store, err := files.NewStore(files.Config{
		Endpoint: cfg.S3Endpoint, Bucket: cfg.S3Bucket, AccessKey: cfg.S3AccessKey, SecretKey: cfg.S3SecretKey,
	})
	if err != nil {
		return err
	}
	fileHandler, err := files.NewHandler(store, events, filepath.Join(cfg.DataDir, "tmp"))
	if err != nil {
		return err
	}
	forwarder := &forward.Forwarder{
		Queue:   events,
		History: canaryguardv1connect.NewHistoryServiceClient(rpc.Internal(cfg.HistoryURL, cfg.ServiceToken)),
	}

	authenticator := &auth.Authenticator{
		Tokens: tokens, Keys: auth.NewRemoteKeys(rpc.Internal(cfg.ControlURL, cfg.ServiceToken)), ServiceToken: cfg.ServiceToken,
	}
	server := rpc.NewServer(authenticator)
	canaryguardv1connect.RegisterTelemetryServiceHandler(server, &ingest.Server{Queue: events})
	mux := app.NewMux()
	// Предел тела 2 МБ, обычный для rpc. В договоре 1 МБ: запас нужен на id и
	// время, которые дописывает агент.
	if err := rpc.Mount(mux, server); err != nil {
		return err
	}
	fileHandler.Routes(mux, authenticator)

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return forwarder.Run(ctx) })
	g.Go(func() error { return app.Every(ctx, 30*time.Second, "report queue", forwarder.Report) })
	g.Go(func() error {
		if err := store.EnsureBucket(ctx); err != nil {
			return err
		}
		return app.Every(ctx, time.Hour, "clean files", store.Clean)
	})
	g.Go(func() error { return app.Serve(ctx, cfg.Addr, mux) })
	return g.Wait()
}
