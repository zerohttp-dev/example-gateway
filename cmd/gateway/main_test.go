package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.zerohttp.dev/zerohttp/v2/zhtest"

	"go.zerohttp.dev/example-gateway/internal/config"
	"go.zerohttp.dev/example-gateway/internal/gateway"
)

func mustRequest(t *testing.T, method, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, nil)
	zhtest.AssertNoError(t, err)
	return req
}

func newTestGateway(t *testing.T, upstreamURL string) *gateway.Gateway {
	t.Helper()
	gw, err := gateway.New(config.GatewayConfig{
		Routes: []config.RouteConfig{
			{
				Name:      "api",
				Path:      "/api",
				Upstreams: []config.UpstreamConfig{{URL: upstreamURL}},
				HealthCheck: config.HealthCheckConfig{
					Path:    "/health",
					Timeout: 2 * time.Second,
				},
			},
		},
	}, nil)
	zhtest.AssertNoError(t, err)
	t.Cleanup(gw.Close)
	return gw
}

func TestNewAppRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "yes")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	cfg := config.Default()
	cfg.Gateway.LoadShedding.Enabled = false

	app := newApp(cfg, newTestGateway(t, upstream.URL), nil)
	ts := httptest.NewServer(app)
	t.Cleanup(ts.Close)

	resp, err := http.DefaultClient.Do(mustRequest(t, http.MethodGet, ts.URL+"/livez"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	resp, err = http.DefaultClient.Do(mustRequest(t, http.MethodGet, ts.URL+"/readyz"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	// Paths not owned by a health endpoint go to the gateway.
	resp, err = http.DefaultClient.Do(mustRequest(t, http.MethodGet, ts.URL+"/api/users"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusOK, resp.StatusCode)
	zhtest.AssertEqual(t, "yes", resp.Header.Get("X-Backend"))
	_ = resp.Body.Close()

	// HEAD is served by the GET catch-all.
	resp, err = http.DefaultClient.Do(mustRequest(t, http.MethodHead, ts.URL+"/api/users"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()
}

func TestLoadSheddingRejectsWhenSaturated(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	cfg := config.Default()
	cfg.Gateway.LoadShedding = config.LoadSheddingConfig{
		Enabled:      true,
		InitialLimit: 1,
		MinLimit:     1,
		MaxLimit:     1,
	}

	app := newApp(cfg, newTestGateway(t, upstream.URL), nil)
	ts := httptest.NewServer(app)
	t.Cleanup(ts.Close)

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/api/slow", nil)
		if err != nil {
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not reach the upstream")
	}

	// The single in-flight request saturates the limit, so the next request
	// is shed with 503 before it reaches the gateway.
	resp, err := http.DefaultClient.Do(mustRequest(t, http.MethodGet, ts.URL+"/api/slow"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusServiceUnavailable, resp.StatusCode)
	_ = resp.Body.Close()

	close(release)
	<-firstDone
}

func TestReadinessFailsWhenUpstreamDown(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	upstreamURL := upstream.URL
	upstream.Close()

	cfg := config.Default()
	cfg.Gateway.LoadShedding.Enabled = false

	app := newApp(cfg, newTestGateway(t, upstreamURL), nil)
	ts := httptest.NewServer(app)
	t.Cleanup(ts.Close)

	resp, err := http.DefaultClient.Do(mustRequest(t, http.MethodGet, ts.URL+"/readyz"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusServiceUnavailable, resp.StatusCode)
	_ = resp.Body.Close()
}

func TestSetupTracerDisabled(t *testing.T) {
	tracerImpl, shutdown, err := setupTracer(&config.Config{})
	zhtest.AssertNoError(t, err)
	zhtest.AssertNil(t, tracerImpl)
	zhtest.AssertNotNil(t, shutdown)
	shutdown()
}

func TestSetupTracerInvalidConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Tracer.Enabled = true
	cfg.Tracer.ServiceName = ""

	_, _, err := setupTracer(cfg)
	if err == nil {
		t.Fatal("expected configuration error")
	}
}

func TestSetupTracerEnabled(t *testing.T) {
	cfg := config.Default()
	cfg.Tracer.Enabled = true
	cfg.Tracer.Endpoint = "127.0.0.1:1"

	tracerImpl, shutdown, err := setupTracer(cfg)
	zhtest.AssertNoError(t, err)
	zhtest.AssertNotNil(t, tracerImpl)
	zhtest.AssertNotNil(t, shutdown)
	shutdown()
}

func TestProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/livez" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	zhtest.AssertEqual(t, 0, probe(strings.TrimPrefix(server.URL, "http://")))

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(failing.Close)
	zhtest.AssertEqual(t, 1, probe(strings.TrimPrefix(failing.URL, "http://")))

	zhtest.AssertEqual(t, 1, probe("not-an-address"))
	zhtest.AssertEqual(t, 1, probe("127.0.0.1:1"))
}

func TestRunTracerError(t *testing.T) {
	cfg := config.Default()
	cfg.Tracer.Enabled = true
	cfg.Tracer.ServiceName = ""

	if err := run(cfg); err == nil {
		t.Fatal("expected tracer configuration error")
	}
}

func TestRunGatewayError(t *testing.T) {
	cfg := config.Default()
	cfg.Tracer.Enabled = false
	cfg.Gateway.Routes = []config.RouteConfig{{
		Name: "bad",
		Auth: config.AuthConfig{Type: "unsupported"},
	}}

	if err := run(cfg); err == nil {
		t.Fatal("expected gateway build error")
	}
}

type fakeServer struct {
	startErr    error
	shutdownErr error
	started     chan struct{}
	release     chan struct{}
	shutdowns   chan struct{}
	once        sync.Once
}

func newFakeServer(startErr, shutdownErr error) *fakeServer {
	return &fakeServer{
		startErr:    startErr,
		shutdownErr: shutdownErr,
		started:     make(chan struct{}),
		release:     make(chan struct{}),
		shutdowns:   make(chan struct{}),
	}
}

func (f *fakeServer) Start(context.Context) error {
	close(f.started)
	if f.startErr != nil {
		return f.startErr
	}
	<-f.release
	return nil
}

func (f *fakeServer) Shutdown(context.Context) error {
	f.once.Do(func() {
		close(f.shutdowns)
		close(f.release)
	})
	return f.shutdownErr
}

func TestServeStartError(t *testing.T) {
	wantErr := errors.New("listen failed")
	err := serve(context.Background(), newFakeServer(wantErr, nil), time.Second)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
}

func TestServeShutdownOnContextCancel(t *testing.T) {
	app := newFakeServer(nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- serve(ctx, app, time.Second) }()

	<-app.started
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not return after cancellation")
	}

	select {
	case <-app.shutdowns:
	default:
		t.Fatal("server was not shut down")
	}
}

func TestServeShutdownError(t *testing.T) {
	wantErr := errors.New("shutdown failed")
	app := newFakeServer(nil, wantErr)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- serve(ctx, app, time.Second) }()

	<-app.started
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, wantErr) {
			t.Fatalf("expected %v, got %v", wantErr, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not return after cancellation")
	}
}
