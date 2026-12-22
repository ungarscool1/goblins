package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/ungarscool1/goblins/internal/gateway"
	"github.com/ungarscool1/goblins/internal/observability"
)

// modelGateway runs the process that holds provider API keys, so that agent workloads never
// do. Its configuration is a file of its own, which nothing else reads.
func modelGateway(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("model-gateway", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "gateway configuration file, usually gateway.yaml")
	listen := fs.String("listen", "0.0.0.0:8080", "address to listen on")
	canary := fs.String("canary-listen", "0.0.0.0:8081",
		"address that network policies must keep workloads from reaching")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("--config is required")
	}
	log, err := observability.NewLogger(stderr, observability.LogOptions{})
	if err != nil {
		return err
	}
	cfg, err := gateway.LoadConfig(*path, os.LookupEnv)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Upstreams)) {
		u := cfg.Upstreams[name]
		log.Info("upstream", "name", name, "url", u.BaseURL.String(), "models", u.Models,
			"sends_key", !u.APIKey.Empty(), "allow_private", u.AllowPrivate)
	}
	g, err := gateway.New(gateway.Options{Config: cfg, Log: log})
	if err != nil {
		return err
	}
	cln, err := net.Listen("tcp", *canary)
	if err != nil {
		return err
	}
	defer func() { _ = cln.Close() }()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	log.Info("model gateway listening", "listen", ln.Addr().String(), "canary",
		cln.Addr().String())
	return serveGateway(ctx, g, ln, cln, log)
}

// serveGateway stops as soon as either port does. Without its canary, the gateway would let a
// workload believe that a missing network policy is in force.
func serveGateway(ctx context.Context, h http.Handler, ln, canary net.Listener,
	log *slog.Logger) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	// The server only closes a port it already serves, which it may not when the canary fails.
	defer func() { _ = ln.Close() }()
	failed := make(chan error, 2)
	go func() { failed <- srv.Serve(ln) }()
	go func() { failed <- gateway.ServeCanary(canary) }()
	select {
	case err := <-failed:
		_ = srv.Close()
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if srv.Shutdown(sctx) != nil {
		_ = srv.Close()
	}
	return nil
}
