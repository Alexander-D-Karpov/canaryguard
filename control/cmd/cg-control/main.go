package main

import (
	"context"
	"strings"

	"github.com/caarlos0/env/v11"

	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/seal"
	"go.akarpov.ru/canaryguard/control/internal/account"
	"go.akarpov.ru/canaryguard/control/internal/api"
	"go.akarpov.ru/canaryguard/control/internal/key"
	"go.akarpov.ru/canaryguard/control/internal/project"
	"go.akarpov.ru/canaryguard/control/internal/scenario"
	"go.akarpov.ru/canaryguard/control/internal/secret"
	"go.akarpov.ru/canaryguard/control/migrations"
)

type config struct {
	Addr          string `env:"ADDR" envDefault:":8080"`
	DatabaseURL   string `env:"DATABASE_URL,required"`
	PublicKey     string `env:"TOKEN_PUBLIC_KEY,required"`
	ServiceToken  string `env:"SERVICE_TOKEN,required"`
	PrivateKey    string `env:"TOKEN_PRIVATE_KEY,required"`
	SealKey       string `env:"SEAL_KEY,required"`
	AdminLogin    string `env:"ADMIN_LOGIN,required"`
	AdminPassword string `env:"ADMIN_PASSWORD,required"`
	// Адрес, по которому открывают интерфейс. С https cookie получает Secure.
	PublicURL string `env:"PUBLIC_URL,required"`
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
	signer, err := auth.NewSigner(cfg.PrivateKey)
	if err != nil {
		return err
	}
	sealKey, err := seal.New(cfg.SealKey)
	if err != nil {
		return err
	}
	db, err := pg.Open(ctx, cfg.DatabaseURL, "control", migrations.FS)
	if err != nil {
		return err
	}
	defer db.Close()

	accounts := account.NewStore(db)
	if err := accounts.Ensure(ctx, cfg.AdminLogin, cfg.AdminPassword); err != nil {
		return err
	}
	keys := key.NewStore(db)
	secrets := secret.NewStore(db, sealKey)

	server := rpc.NewServer(&auth.Authenticator{Tokens: tokens, Keys: keys, ServiceToken: cfg.ServiceToken})
	canaryguardv1connect.RegisterAuthServiceHandler(server, &api.Auth{
		Accounts: accounts, Keys: keys, Signer: signer, SecureCookie: strings.HasPrefix(cfg.PublicURL, "https://"),
	})
	canaryguardv1connect.RegisterKeyServiceHandler(server, &api.Keys{Store: keys})
	canaryguardv1connect.RegisterProjectServiceHandler(server, &api.Projects{Store: project.NewStore(db)})
	canaryguardv1connect.RegisterScenarioServiceHandler(server, &api.Scenarios{Store: scenario.NewStore(db, secrets)})
	canaryguardv1connect.RegisterSecretServiceHandler(server, &api.Secrets{Store: secrets})

	mux := app.NewMux()
	if err := rpc.Mount(mux, server); err != nil {
		return err
	}
	return app.Serve(ctx, cfg.Addr, mux)
}
