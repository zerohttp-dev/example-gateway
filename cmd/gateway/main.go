package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	zh "go.zerohttp.dev/zerohttp/v2"
	"go.zerohttp.dev/zerohttp/v2/healthcheck"
	"go.zerohttp.dev/zerohttp/v2/metrics"
	"go.zerohttp.dev/zerohttp/v2/middleware/loadshed"
	"go.zerohttp.dev/zerohttp/v2/middleware/tracer"

	"go.zerohttp.dev/example-gateway/internal/config"
	"go.zerohttp.dev/example-gateway/internal/gateway"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		if errors.Is(err, config.ErrHelp) {
			return
		}
		log.Fatalf("config: %v", err)
	}

	if cfg.Healthcheck {
		os.Exit(probe(cfg.Server.BindAddr))
	}

	if err := run(cfg); err != nil {
		log.Fatal(err)
	}
}

func run(cfg *config.Config) error {
	obs, shutdownObs, err := setupObservability(context.Background(), cfg)
	if err != nil {
		return err
	}
	if shutdownObs != nil {
		defer func() { _ = shutdownObs() }()
	}
	if cfg.OTel.Enabled {
		log.Printf("OpenTelemetry enabled (service=%s, protocol=%s, endpoint=%s, export_interval=%s, insecure=%t)",
			cfg.OTel.ServiceName, cfg.OTel.Protocol, cfg.OTel.Endpoint, cfg.OTel.ExportInterval, cfg.OTel.Insecure)
	}

	var transport http.RoundTripper
	if cfg.OTel.Enabled {
		transport = otelhttp.NewTransport(http.DefaultTransport)
	} else {
		transport = http.DefaultTransport
	}

	gw, err := gateway.New(cfg.Gateway, transport)
	if err != nil {
		return fmt.Errorf("build gateway: %w", err)
	}
	defer gw.Close()

	app := newApp(cfg, gw, obs)

	return serve(context.Background(), app, cfg.Server.ShutdownTimeout)
}

// appServer is the part of the server used during startup and shutdown.
type appServer interface {
	Start(context.Context) error
	Shutdown(context.Context) error
}

// serve runs app until it fails or ctx is canceled, then shuts it down.
func serve(ctx context.Context, app appServer, timeout time.Duration) error {
	errCh := make(chan error, 1)
	// The server outlives a canceled parent context; shutdown is handled
	// explicitly below so the process can drain in-flight requests.
	startCtx := context.WithoutCancel(ctx)
	go func() {
		errCh <- app.Start(startCtx)
	}()

	signalCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		return err
	case <-signalCtx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return app.Shutdown(shutdownCtx)
	}
}

// newApp wires the zerohttp server, observability, health checks, and the
// gateway catch-all routes.
func newApp(cfg *config.Config, gw *gateway.Gateway, obs observability) *zh.Server {
	httpServer := zh.DefaultHTTPServer()
	httpServer.Addr = cfg.Server.BindAddr
	appCfg := zh.Config{
		HTTP: zh.HTTPConfig{Server: httpServer},
		Metrics: metrics.Config{
			Enabled:       new(obs.observer != nil),
			Observer:      obs.observer,
			ExcludedPaths: []string{"/livez", "/readyz", "/startupz"},
		},
	}
	if obs.logger != nil {
		appCfg.Logger = obs.logger
	}
	if obs.tracer != nil {
		appCfg.Tracer = tracer.Config{TracerField: obs.tracer}
	}

	app := zh.New(appCfg)

	if obs.registry != nil {
		app.Use(withMetricsRegistry(obs.registry))
	}

	if cfg.Gateway.LoadShedding.Enabled {
		app.Use(loadshed.New(loadshed.Config{
			InitialLimit:  cfg.Gateway.LoadShedding.InitialLimit,
			MinLimit:      cfg.Gateway.LoadShedding.MinLimit,
			MaxLimit:      cfg.Gateway.LoadShedding.MaxLimit,
			ExcludedPaths: []string{"/livez", "/readyz", "/startupz"},
		}))
	}

	healthcheck.New(app, healthcheck.Config{
		ReadinessHandler: readinessHandler(gw),
	})

	// The gateway owns every other path and method. GET also serves HEAD.
	app.GET("/{path...}", gw)
	app.POST("/{path...}", gw)
	app.PUT("/{path...}", gw)
	app.PATCH("/{path...}", gw)
	app.DELETE("/{path...}", gw)
	app.OPTIONS("/{path...}", gw)
	app.CONNECT("/{path...}", gw)

	return app
}

// withMetricsRegistry exposes the OTel registry adapter to route middleware
// and handlers that record custom metrics through the zerohttp registry API.
func withMetricsRegistry(reg metrics.Registry) zh.MiddlewareFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(metrics.WithRegistry(r.Context(), reg)))
		})
	}
}

// readinessHandler reports ready only when every route has at least one
// healthy upstream.
func readinessHandler(gw *gateway.Gateway) zh.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		statuses := gw.Status(ctx)
		ready := len(statuses) > 0
		for _, status := range statuses {
			if !status.Healthy {
				ready = false
				break
			}
		}

		code := http.StatusOK
		if !ready {
			code = http.StatusServiceUnavailable
		}
		return zh.Render.JSON(w, code, zh.M{"ready": ready, "routes": statuses})
	}
}

// probe checks the local liveness endpoint and returns a process exit code.
func probe(bindAddr string) int {
	host, port, err := net.SplitHostPort(bindAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid bind address %q: %v\n", bindAddr, err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/livez", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "unhealthy: status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}
