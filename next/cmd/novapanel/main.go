package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"github.com/md-riaz/NovaPanel/next/internal/bootstrap"
	"github.com/md-riaz/NovaPanel/next/internal/hostruntime"
	"github.com/md-riaz/NovaPanel/next/internal/jobs"
	laravel "go.laravel.com"
)

func main() {
	store := new(jobs.Store)
	mode := "serve"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "serve", "worker", "executor", "recover-configuration":
		if len(os.Args) > 2 {
			log.Fatalf("%s accepts settings through the environment", mode)
		}
		if err := run(mode, store); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatal(err)
		}
	default:
		laravel.Run(bootstrap.Options(store))
	}
}

func run(mode string, store *jobs.Store) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	address := env("PANEL_LISTEN", "127.0.0.1:8183")
	socket := env("PANEL_RUNTIME_SOCKET", "/run/novapanel-runtime/host.sock")
	if mode == "executor" || mode == "recover-configuration" {
		setting := hostruntime.Config{
			Root:            env("PANEL_RUNTIME_ROOT", "/var/lib/novapanel/runtime"),
			Socket:          socket,
			WorkerUser:      env("PANEL_WORKER_USER", "novapanel-worker"),
			PanelAddress:    address,
			PublicAddress:   env("PANEL_PUBLIC_ADDRESS", ":80"),
			ACMEURL:         os.Getenv("PANEL_ACME_URL"),
			ACMEEmail:       os.Getenv("PANEL_ACME_EMAIL"),
			DNSResolver:     os.Getenv("PANEL_DNS_RESOLVER"),
			ExpectedAddress: os.Getenv("PANEL_PUBLIC_IP"),
		}
		if mode == "recover-configuration" {
			return hostruntime.RecoverConfiguration(setting)
		}
		return hostruntime.Serve(ctx, setting)
	}
	if os.Geteuid() == 0 {
		return fmt.Errorf("run the %s as an unprivileged user", mode)
	}
	app, err := laravel.New(bootstrap.Options(store))
	if err != nil {
		return err
	}
	defer app.Close()
	if mode == "worker" {
		return store.Run(app.Context(ctx), hostruntime.Client{Socket: socket})
	}
	if err := localAddress(address); err != nil {
		return err
	}
	if app.Config().App.Key == "" {
		return errors.New("APP_KEY is required for encrypted browser sessions")
	}
	if err := dashboardURL(app.Config().App.URL); err != nil {
		return err
	}
	return app.Serve(ctx, address)
}

func localAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("PANEL_LISTEN must use a loopback IP address")
	}
	return nil
}

func dashboardURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("APP_URL must be an HTTP or HTTPS origin")
	}
	if parsed.Scheme == "https" {
		return nil
	}
	host := parsed.Hostname()
	if parsed.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback()) {
		return nil
	}
	return errors.New("APP_URL must use HTTPS for a non-loopback hostname")
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
