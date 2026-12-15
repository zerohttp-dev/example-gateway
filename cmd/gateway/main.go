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
	zcotlp "go.zerohttp.dev/contrib/middleware/tracer/otel/otlp/v2"
	zh "go.zerohttp.dev/zerohttp/v2"
	"go.zerohttp.dev/zerohttp/v2/healthcheck"
	"go.zerohttp.dev/zerohttp/v2/metrics"
	"go.zerohttp.dev/zerohttp/v2/middleware/loadshed"
	"go.zerohttp.dev/zerohttp/v2/middleware/tracer"
	"go.zerohttp.dev/zerohttp/v2/trace"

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
	tracerImpl, shutdownTracer, err := setupTracer(cfg)
	if err != nil {
		return err
	}
	defer shutdownTracer()

	var transport http.RoundTripper
	if cfg.Tracer.Enabled {
		transport = otelhttp.NewTransport(http.DefaultTransport)
	} else {
		transport = http.DefaultTransport
	}

	gw, err := gateway.New(cfg.Gateway, transport)
	if err != nil {
		return fmt.Errorf("build gateway: %w", err)
	}
	defer gw.Close()

	app := newApp(cfg, gw, tracerImpl)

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

func setupTracer(cfg *config.Config) (trace.Tracer, func(), error) {
	if !cfg.Tracer.Enabled {
		return nil, func() {}, nil
	}

	tracerImpl, shutdown, err := zcotlp.NewGRPC(context.Background(), zcotlp.Config{
		ServiceName: cfg.Tracer.ServiceName,
		Endpoint:    cfg.Tracer.Endpoint,
		Insecure:    cfg.Tracer.Insecure,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("setup tracer: %w", err)
	}
	return tracerImpl, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdown(shutdownCtx)
	}, nil
}

// newApp wires the zerohttp server, observability, health checks, and the
// gateway catch-all routes.
func newApp(cfg *config.Config, gw *gateway.Gateway, tracerImpl trace.Tracer) *zh.Server {
	metricsAddr := cfg.Metrics.Addr
	httpServer := zh.DefaultHTTPServer()
	httpServer.Addr = cfg.Server.BindAddr
	appCfg := zh.Config{
		HTTP: zh.HTTPConfig{Server: httpServer},
		Metrics: metrics.Config{
			Enabled:       new(true),
			Endpoint:      "/metrics",
			ServerAddr:    &metricsAddr,
			ExcludedPaths: []string{"/livez", "/readyz", "/startupz"},
		},
	}
	if tracerImpl != nil {
		appCfg.Tracer = tracer.Config{TracerField: tracerImpl}
	}

	app := zh.New(appCfg)

	if cfg.Gateway.LoadShedding.Enabled {
		app.Use(loadshed.New(loadshed.Config{
			InitialLimit:  cfg.Gateway.LoadShedding.InitialLimit,
			MinLimit:      cfg.Gateway.LoadShedding.MinLimit,
			MaxLimit:      cfg.Gateway.LoadShedding.MaxLimit,
			ExcludedPaths: []string{"/livez", "/readyz", "/startupz", "/metrics"},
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
