package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpclient"
	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpserver"
	"github.com/EduardoLaranjo/gonise/src/internal/foundation/logger"
	"github.com/EduardoLaranjo/gonise/src/internal/notify"
	"github.com/EduardoLaranjo/gonise/src/internal/plugins"
)

const (
	apiTitle        = "Apprise API"
	apiVersion      = "2.4.0"
	maxRequestBytes = 10 << 20
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		cfg, err := httpserver.LoadConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := httpserver.Healthcheck(ctx, cfg.Addr()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	slogger, err := logger.NewFromEnv(os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	slog.SetDefault(slogger)

	slogger.Info("starting")

	err = Run(ctx, slogger)
	if errors.Is(err, context.Canceled) {
		slogger.Info("exited")
		return
	}
	if err != nil {
		slogger.Error("server stopped with error", "error", err)
		os.Exit(1)
	}

	slogger.Info("exited")
}

// Run wires dependencies, registers Huma endpoints, and serves HTTP until ctx is canceled.
func Run(ctx context.Context, slogger *slog.Logger) error {
	httpClient, err := httpclient.NewFromEnv()
	if err != nil {
		return fmt.Errorf("create http client: %w", err)
	}

	registry, err := notify.NewRegistry(plugins.All(httpClient)...)
	if err != nil {
		return fmt.Errorf("register plugins: %w", err)
	}

	var opts []notify.ServiceOption
	if statelessURLs := strings.TrimSpace(os.Getenv("APPRISE_STATELESS_URLS")); statelessURLs != "" {
		opts = append(opts, notify.WithStatelessURLs([]string{statelessURLs}))
	}
	if rawConcurrency := strings.TrimSpace(os.Getenv("GONISE_CONCURRENCY")); rawConcurrency != "" {
		n, err := strconv.Atoi(rawConcurrency)
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid GONISE_CONCURRENCY %q: must be a positive integer", rawConcurrency)
		}
		opts = append(opts, notify.WithConcurrency(n))
	}

	notifyService := notify.NewService(registry, slogger, opts...)

	router := chi.NewMux()
	router.Use(httpserver.RequestLogger(slogger))
	router.Use(middleware.Recoverer)
	router.Use(httpserver.MaxBodyBytes(maxRequestBytes))

	api := httpserver.NewAPI(router, apiTitle, apiVersion)
	httpserver.RegisterStatus(api, httpserver.StatusOptions{
		StatelessEnabled: true,
		MaxAttachments:   notify.MaxAttachments,
		AttachSize:       notify.MaxAttachmentBytes >> 20,
	})
	notify.RegisterHandlers(api, notifyService, slogger)

	return httpserver.Run(ctx, router, slogger)
}
