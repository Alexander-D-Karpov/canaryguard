package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"golang.org/x/sync/errgroup"

	"go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1/canaryguardv1connect"
	"go.akarpov.ru/canaryguard/common/app"
	"go.akarpov.ru/canaryguard/common/rpc"
	"go.akarpov.ru/canaryguard/common/valid"
	"go.truskovsky.ru/canaryguard/agent/internal/docker"
	"go.truskovsky.ru/canaryguard/agent/internal/outbox"
	"go.truskovsky.ru/canaryguard/agent/internal/relay"
	"go.truskovsky.ru/canaryguard/agent/internal/runner"
	"go.truskovsky.ru/canaryguard/agent/internal/worker"
)

const drainLimit = 10 * time.Second

type config struct {
	ServerURL string `env:"SERVER_URL,required"`
	// Отдельный ключ на агента позволяет отозвать доступ одной машины.
	Key     string `env:"AGENT_KEY,required"`
	Name    string `env:"AGENT_NAME,required"`
	Pool    string `env:"AGENT_POOL,required"`
	Slots   int    `env:"AGENT_SLOTS" envDefault:"2"`
	DataDir string `env:"DATA_DIR" envDefault:"/data"`
	// Пустой список разрешает любые образы.
	AllowedImages []string `env:"ALLOWED_IMAGES"`
	Network       string   `env:"RUN_NETWORK" envDefault:"canaryguard-runs"`
	RelayAddr     string   `env:"RELAY_ADDR" envDefault:":4000"`
	RelayURL      string   `env:"RELAY_URL" envDefault:"http://agent:4000"`
}

func (c *config) check() error {
	c.ServerURL = strings.TrimRight(c.ServerURL, "/")
	if c.Slots < 1 || c.Slots > 64 {
		return fmt.Errorf("AGENT_SLOTS is %d, want 1 to 64", c.Slots)
	}
	for _, p := range c.AllowedImages {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("ALLOWED_IMAGES: pattern %q: %w", p, err)
		}
	}
	return valid.Pool(c.Pool)
}

func main() { app.Main(run) }

func run(ctx context.Context) (err error) {
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return err
	}
	if err := cfg.check(); err != nil {
		return err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.HTTP2 = rpc.Pings
	platform := &http.Client{Transport: transport}
	agents := canaryguardv1connect.NewAgentServiceClient(rpc.External(platform, cfg.ServerURL, cfg.Key))

	engine, err := docker.New(ctx, cfg.Name, cfg.Network)
	if err != nil {
		return err
	}
	defer engine.Close()
	events, err := outbox.OpenEvents(cfg.DataDir, platform, cfg.ServerURL)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, events.Close()) }()
	files, err := outbox.OpenFiles(cfg.DataDir, platform, cfg.ServerURL)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, files.Close()) }()
	results, err := outbox.OpenResults(cfg.DataDir, events, agents)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, results.Close()) }()
	if err := worker.Clean(ctx, engine, results.Put); err != nil {
		return fmt.Errorf("clean up containers: %w", err)
	}

	sessions := relay.NewSessions()
	handler, err := (&relay.Relay{Sessions: sessions, Events: events, Files: files}).Handler()
	if err != nil {
		return err
	}
	tests := &runner.Runner{
		Engine: engine, Sessions: sessions, Put: events.Put, RelayURL: cfg.RelayURL, AllowedImages: cfg.AllowedImages,
	}
	workers := &worker.Workers{Agents: agents, Run: tests.Run, Done: results.Put, Agent: cfg.Name, Pool: cfg.Pool, Slots: cfg.Slots}

	// Приём и отправка живут дольше работников: тестам, которые останавливают,
	// ещё нужно сдать последние события.
	background, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	g, background := errgroup.WithContext(background)
	g.Go(func() error { return app.Serve(background, cfg.RelayAddr, handler) })
	g.Go(func() error { return events.Run(background) })
	g.Go(func() error { return files.Run(background) })
	g.Go(func() error { return results.Run(background) })
	g.Go(func() error {
		defer stop()
		work, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(background, cancel)()
		slog.InfoContext(ctx, "waiting for jobs", "server", cfg.ServerURL, "agent", cfg.Name, "pool", cfg.Pool, "slots", cfg.Slots)
		workers.Work(work)

		deadline := time.Now().Add(drainLimit)
		sent := events.Drain(background, time.Until(deadline))
		sent = results.Drain(background, time.Until(deadline)) && sent
		sent = files.Drain(background, time.Until(deadline)) && sent
		if !sent {
			slog.WarnContext(ctx, "not everything is sent, the rest will go after the restart")
		}
		return nil
	})
	return g.Wait()
}
