// Command server runs the HTTP API, dispatch worker or both.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	"tomato-live/internal/support"
	"tomato-live/internal/tracking"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	migrate "tomato-live/db"
	"tomato-live/internal/auth"
	"tomato-live/internal/config"
	"tomato-live/internal/dispatch"
	"tomato-live/internal/eval"
	"tomato-live/internal/observability"
	"tomato-live/internal/orders"
	"tomato-live/internal/payments"
	"tomato-live/internal/riders"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "tomato-live"))
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	shutdownTracing := observability.Configure()
	defer shutdownTracing()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer db.Close()
	startup, cancelStartup := context.WithTimeout(ctx, 30*time.Second)
	defer cancelStartup()
	// A new database may still be initializing when the platform starts the API.
	for db.Ping(startup) != nil {
		select {
		case <-startup.Done():
			return errors.New("database unavailable at startup")
		case <-time.After(time.Second):
		}
	}
	if err := migrate.Migrate(startup, db); err != nil {
		return errors.New("database migration failed")
	}
	cache := redis.NewClient(cfg.Redis)
	defer cache.Close()
	router := observability.Router(db.Ping, func(ctx context.Context) error { return cache.Ping(ctx).Err() })
	tokens, err := auth.NewTokens(cfg.JWTSecret)
	if err != nil {
		return err
	}
	locations := riders.NewStore(cache)
	offers := dispatch.New(db, locations, cfg.RadiusKM)
	if cfg.Mode != "api" {
		shutdown, err := offers.Start(ctx, cache)
		if err != nil {
			return err
		}
		defer shutdown()
		if cfg.Mode == "worker" {
			srv := http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, Addr: cfg.Address, Handler: router, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
			done := make(chan error, 1)
			go func() { done <- srv.ListenAndServe() }()
			slog.Info("starting worker health server", "address", cfg.Address)
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
				timeout, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return srv.Shutdown(timeout)
			}
		}
	}
	gateway := tracking.Gateway{Routes: tracking.Postgres{Pool: db}, Cache: cache}
	gateway.Register(router, tokens)
	model, err := support.NewGemini(ctx, cfg.GeminiKey, cfg.GeminiModel)
	if err != nil {
		slog.Warn("Gemini unavailable, using local support tools")
	} else if model == nil {
		slog.Info("GEMINI_API_KEY unset, using local support tools")
	}
	support.Register(router, tokens, support.Service{Orders: support.Postgres{Pool: db}, Tracking: gateway, Model: model})
	dispatch.Register(router, offers, tokens, gateway)
	orders.Register(router, db, tokens, gateway)
	payments.Register(router, db, []byte(cfg.WebhookSecret))
	riders.Register(router, locations, tokens)
	if cfg.Eval {
		eval.Register(router, db, tokens, locations)
	}
	srv := http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, Addr: cfg.Address, Handler: observability.RateLimit(cache, router), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 90 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	slog.Info("starting HTTP server", "address", cfg.Address)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		timeout, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(timeout)
	}
}
