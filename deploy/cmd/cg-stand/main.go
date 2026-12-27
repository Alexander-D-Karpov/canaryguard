package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/caarlos0/env/v11"

	"go.akarpov.ru/canaryguard/deploy/internal/e2e"
	"go.akarpov.ru/canaryguard/deploy/internal/stand"
)

type config struct {
	ServerURL  string `env:"SERVER_URL" envDefault:"http://localhost:8090"`
	ShopURL    string `env:"SHOP_URL" envDefault:"http://localhost:8091"`
	Login      string `env:"ADMIN_LOGIN,required"`
	Password   string `env:"ADMIN_PASSWORD,required"`
	AgentKey   string `env:"AGENT_KEY"`
	Pool       string `env:"AGENT_POOL" envDefault:"cloud"`
	Project    string `env:"COMPOSE_PROJECT" envDefault:"canaryguard"`
	PrivateKey string `env:"TOKEN_PRIVATE_KEY"`
}

const usage = `commands:
  agent-key   print a new agent key, or nothing if AGENT_KEY still works
  load-key    print a key for cg-load
  demo        add the demo scenarios, -browser adds the browser one
  smoke       check the main path
  e2e         break things and check that nothing is lost, -only 3,5 runs some`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "cg-stand:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet(args[0], flag.ExitOnError)
	browser := flags.Bool("browser", false, "add the scenario that needs the browser image")
	only := flags.String("only", "", "numbers of the checks to run")
	_ = flags.Parse(args[1:])

	c, err := stand.Login(ctx, cfg.ServerURL, cfg.Login, cfg.Password)
	if err != nil {
		return err
	}
	say := func(s string) { fmt.Println(s) }
	switch args[0] {
	case "agent-key":
		key, err := stand.AgentKey(ctx, c, cfg.AgentKey, cfg.Pool)
		fmt.Print(key)
		return err
	case "load-key":
		key, err := stand.LoadKey(ctx, c)
		fmt.Print(key)
		return err
	case "demo":
		return stand.Demo(ctx, c, cfg.Pool, *browser, say)
	case "smoke":
		return stand.Smoke(ctx, c, cfg.Pool, say)
	case "e2e":
		return e2e.Run(ctx, e2e.Config{Client: c, Pool: cfg.Pool, ShopURL: cfg.ShopURL, Project: cfg.Project, PrivateKey: cfg.PrivateKey, Only: *only}, say)
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}
