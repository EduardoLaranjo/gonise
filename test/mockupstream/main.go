package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const (
	defaultMockHosts   = "api.pushover.net"
	defaultCAOutPath   = "/certs/ca.crt"
	defaultHTTPSAddr   = ":443"
	defaultControlAddr = ":9000"
)

type config struct {
	hosts       []string
	caOutPath   string
	httpsAddr   string
	controlAddr string
}

func loadConfig() config {
	rawHosts := envOrDefault("MOCK_HOSTS", defaultMockHosts)
	var hosts []string
	for _, h := range strings.Split(rawHosts, ",") {
		if trimmed := strings.TrimSpace(h); trimmed != "" {
			hosts = append(hosts, trimmed)
		}
	}

	return config{
		hosts:       hosts,
		caOutPath:   envOrDefault("CA_OUT_PATH", defaultCAOutPath),
		httpsAddr:   envOrDefault("HTTPS_ADDR", defaultHTTPSAddr),
		controlAddr: envOrDefault("CONTROL_ADDR", defaultControlAddr),
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := loadConfig()

	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := runHealthcheck(ctx, cfg.controlAddr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	err := run(ctx, cfg, logger)
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		logger.Error("mockupstream stopped with error", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, logger *slog.Logger) error {
	certs, err := generateEphemeralCerts(cfg.hosts)
	if err != nil {
		return fmt.Errorf("generate certs: %w", err)
	}

	if err := writeFileAtomic(cfg.caOutPath, certs.caPEM); err != nil {
		return fmt.Errorf("write CA cert: %w", err)
	}
	logger.Info("wrote ephemeral CA certificate", "path", cfg.caOutPath, "hosts", cfg.hosts)

	rec := NewRecorder()

	tlsLn, err := net.Listen("tcp", cfg.httpsAddr)
	if err != nil {
		return fmt.Errorf("listen https: %w", err)
	}

	ctrlLn, err := net.Listen("tcp", cfg.controlAddr)
	if err != nil {
		_ = tlsLn.Close()
		return fmt.Errorf("listen control: %w", err)
	}

	httpsServer := &http.Server{
		Handler:           rec.UpstreamHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certs.tlsCert},
		},
	}

	controlServer := &http.Server{
		Handler:           rec.ControlHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	go func() {
		logger.Info("listening https", "addr", tlsLn.Addr().String())
		err := httpsServer.ServeTLS(tlsLn, "", "")
		if errors.Is(err, http.ErrServerClosed) {
			return
		}
		if err != nil {
			cancel(fmt.Errorf("serve https: %w", err))
		}
	}()

	go func() {
		logger.Info("listening control", "addr", ctrlLn.Addr().String())
		err := controlServer.Serve(ctrlLn)
		if errors.Is(err, http.ErrServerClosed) {
			return
		}
		if err != nil {
			cancel(fmt.Errorf("serve control: %w", err))
		}
	}()

	<-ctx.Done()

	cause := context.Cause(ctx)
	if cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
		_ = httpsServer.Close()
		_ = controlServer.Close()
		return cause
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	_ = httpsServer.Shutdown(shutdownCtx)
	_ = controlServer.Shutdown(shutdownCtx)
	return nil
}

func runHealthcheck(ctx context.Context, controlAddr string) error {
	_, port, err := net.SplitHostPort(controlAddr)
	if err != nil {
		return fmt.Errorf("invalid control address %q: %w", controlAddr, err)
	}

	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+"/_health", nil)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected health status: %s", resp.Status)
	}
	return nil
}
