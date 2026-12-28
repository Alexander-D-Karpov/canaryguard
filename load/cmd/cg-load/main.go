// Команда cg-load выпускает токены нагрузки и сверяет принятые события с историей.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"go.akarpov.ru/canaryguard/load/internal/load"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "cg-load:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("want a command: tokens or run")
	}
	flags := flag.NewFlagSet(args[0], flag.ExitOnError)
	switch args[0] {
	case "tokens":
		n := flags.Int("n", 200, "canaries")
		ttl := flags.Duration("ttl", 24*time.Hour, "how long the tokens work")
		_ = flags.Parse(args[1:])
		canaries, err := load.NewCanaries(os.Getenv("TOKEN_PRIVATE_KEY"), *n, *ttl)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(canaries)
	case "run":
		return test(ctx, flags, args[1:])
	default:
		return fmt.Errorf("unknown command %q, want tokens or run", args[0])
	}
}

func test(ctx context.Context, flags *flag.FlagSet, args []string) error {
	cfg := load.Config{Key: os.Getenv("CG_KEY")}
	tokens := flags.String("tokens", "tokens.json", "file made by cg-load tokens")
	report := flags.String("report", "", "where to write the report, stdout by default")
	flags.StringVar(&cfg.URL, "url", "http://localhost:8090", "platform address")
	flags.Float64Var(&cfg.Rate, "rate", 2000, "events per second")
	flags.DurationVar(&cfg.Duration, "duration", 10*time.Minute, "how long to send")
	flags.DurationVar(&cfg.Baseline, "baseline", 30*time.Second, "how long to measure control without load")
	flags.DurationVar(&cfg.Quiet, "quiet", time.Minute, "how long to wait for late events")
	flags.Uint64Var(&cfg.Seed, "seed", 1, "seed of the random data")
	flags.StringVar(&cfg.Note, "note", "", "hardware and anything else worth knowing")
	_ = flags.Parse(args)
	if cfg.Key == "" {
		return errors.New("CG_KEY is not set")
	}
	var err error
	if cfg.Canaries, err = load.ReadCanaries(*tokens); err != nil {
		return err
	}
	cfg.Note = fmt.Sprintf("Client: %s/%s, %d CPU. %s", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), cfg.Note)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = len(cfg.Canaries) + 20
	transport.MaxIdleConns = 0
	cfg.HTTP = &http.Client{Transport: transport}

	result, err := load.Run(ctx, cfg, func(s string) { fmt.Fprintln(os.Stderr, s) })
	if err != nil {
		return err
	}
	text := result.Markdown()
	if *report == "" {
		fmt.Print(text)
	} else if err := os.WriteFile(*report, []byte(text), 0o600); err != nil {
		return err
	}
	if !result.OK() {
		return errors.New("some goals are missed, see the report")
	}
	return nil
}
