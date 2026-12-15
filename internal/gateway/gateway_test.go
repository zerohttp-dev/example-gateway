package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"go.zerohttp.dev/zerohttp/v2/middleware/jwtauth"
	"go.zerohttp.dev/zerohttp/v2/zhtest"

	"go.zerohttp.dev/example-gateway/internal/config"
)

func newUpstream(t *testing.T, name string, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Upstream", name)
		for _, header := range []string{"X-User-ID", "X-Scopes", "X-Auth-Type", "X-API-Key"} {
			if value := r.Header.Get(header); value != "" {
				w.Header().Set("Echo-"+header, value)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(name))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func newGateway(t *testing.T, routes ...config.RouteConfig) *Gateway {
	t.Helper()
	g, err := New(config.GatewayConfig{Routes: routes}, nil)
	zhtest.AssertNoError(t, err)
	t.Cleanup(g.Close)
	return g
}

func upstream(url string) config.UpstreamConfig {
	return config.UpstreamConfig{URL: url}
}

func serve(g *Gateway, method, target, host string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	if host != "" {
		req.Host = host
	}
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec
}

func TestRoutesByPath(t *testing.T) {
	users, _ := newUpstream(t, "users", http.StatusOK)
	orders, _ := newUpstream(t, "orders", http.StatusOK)

	g := newGateway(t,
		config.RouteConfig{Name: "users", Path: "/users", Upstreams: []config.UpstreamConfig{upstream(users.URL)}},
		config.RouteConfig{Name: "orders", Path: "/orders", Upstreams: []config.UpstreamConfig{upstream(orders.URL)}},
	)

	rec := serve(g, http.MethodGet, "/users/123", "")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "users", rec.Header().Get("X-Upstream"))
	zhtest.AssertEqual(t, "users", rec.Header().Get("X-Gateway-Route"))

	rec = serve(g, http.MethodGet, "/orders/456", "")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "orders", rec.Header().Get("X-Upstream"))

	rec = serve(g, http.MethodGet, "/other", "")
	zhtest.AssertEqual(t, http.StatusNotFound, rec.Code)
}

func TestPathPrefixDoesNotMatchPartialSegment(t *testing.T) {
	up, hits := newUpstream(t, "users", http.StatusOK)
	g := newGateway(t, config.RouteConfig{Name: "users", Path: "/users", Upstreams: []config.UpstreamConfig{upstream(up.URL)}})

	rec := serve(g, http.MethodGet, "/users-admin", "")
	zhtest.AssertEqual(t, http.StatusNotFound, rec.Code)
	zhtest.AssertEqual(t, int32(0), hits.Load())

	rec = serve(g, http.MethodGet, "/users", "")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, int32(1), hits.Load())
}

func TestRoutesByHost(t *testing.T) {
	up, _ := newUpstream(t, "api", http.StatusOK)
	g := newGateway(t, config.RouteConfig{
		Name:      "api",
		Host:      "api.example.com",
		Path:      "/",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
	})

	rec := serve(g, http.MethodGet, "/anything", "api.example.com:8080")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)

	rec = serve(g, http.MethodGet, "/anything", "other.example.com")
	zhtest.AssertEqual(t, http.StatusNotFound, rec.Code)
}

func TestStripPrefix(t *testing.T) {
	var gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)

	g := newGateway(t, config.RouteConfig{
		Name:        "api",
		Path:        "/api",
		StripPrefix: "/api",
		Upstreams:   []config.UpstreamConfig{upstream(up.URL)},
	})

	rec := serve(g, http.MethodGet, "/api/users", "")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "/users", gotPath)
}

func TestLoadBalancesAcrossUpstreams(t *testing.T) {
	first, firstHits := newUpstream(t, "first", http.StatusOK)
	second, secondHits := newUpstream(t, "second", http.StatusOK)

	g := newGateway(t, config.RouteConfig{
		Name:         "users",
		Path:         "/users",
		Upstreams:    []config.UpstreamConfig{upstream(first.URL), upstream(second.URL)},
		LoadBalancer: "round_robin",
	})

	rec := serve(g, http.MethodGet, "/users", "")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	serve(g, http.MethodGet, "/users", "")

	zhtest.AssertEqual(t, int32(1), firstHits.Load())
	zhtest.AssertEqual(t, int32(1), secondHits.Load())
}

func TestWeightedLoadBalancing(t *testing.T) {
	heavy, heavyHits := newUpstream(t, "heavy", http.StatusOK)
	light, lightHits := newUpstream(t, "light", http.StatusOK)

	g := newGateway(t, config.RouteConfig{
		Name: "users",
		Path: "/users",
		Upstreams: []config.UpstreamConfig{
			{URL: heavy.URL, Weight: 9},
			{URL: light.URL, Weight: 1},
		},
		LoadBalancer: "random",
	})

	const requests = 50
	for range requests {
		serve(g, http.MethodGet, "/users", "")
	}

	zhtest.AssertGreater(t, int(heavyHits.Load()), int(lightHits.Load()))
	zhtest.AssertEqual(t, int32(requests), heavyHits.Load()+lightHits.Load())
}

func TestRateLimit(t *testing.T) {
	up, _ := newUpstream(t, "users", http.StatusOK)
	g := newGateway(t, config.RouteConfig{
		Name:      "users",
		Path:      "/users",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
		RateLimit: config.RateLimitConfig{Enabled: true, Rate: 1, Window: time.Minute},
	})

	rec := serve(g, http.MethodGet, "/users", "")
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)

	rec = serve(g, http.MethodGet, "/users", "")
	zhtest.AssertEqual(t, http.StatusTooManyRequests, rec.Code)
}

func TestCircuitBreaker(t *testing.T) {
	up, hits := newUpstream(t, "failing", http.StatusInternalServerError)
	g := newGateway(t, config.RouteConfig{
		Name:      "users",
		Path:      "/users",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
		CircuitBreaker: config.CircuitBreakerConfig{
			Enabled:          true,
			FailureThreshold: 1,
			RecoveryTimeout:  time.Hour,
			SuccessThreshold: 1,
		},
	})

	rec := serve(g, http.MethodGet, "/users/1", "")
	zhtest.AssertEqual(t, http.StatusInternalServerError, rec.Code)

	rec = serve(g, http.MethodGet, "/users/1", "")
	zhtest.AssertEqual(t, http.StatusServiceUnavailable, rec.Code)
	zhtest.AssertEqual(t, int32(1), hits.Load())
}

func TestTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(slow.Close)

	g := newGateway(t, config.RouteConfig{
		Name:      "slow",
		Path:      "/slow",
		Upstreams: []config.UpstreamConfig{upstream(slow.URL)},
		Timeout:   50 * time.Millisecond,
	})

	rec := serve(g, http.MethodGet, "/slow", "")
	zhtest.AssertEqual(t, http.StatusGatewayTimeout, rec.Code)
}

func TestAPIKeyAuth(t *testing.T) {
	up, _ := newUpstream(t, "internal", http.StatusOK)
	g := newGateway(t, config.RouteConfig{
		Name:      "internal",
		Path:      "/internal",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
		Auth: config.AuthConfig{
			Type:   "api_key",
			APIKey: config.APIKeyConfig{Header: "X-API-Key", Keys: []string{"secret-key"}},
		},
	})

	rec := serve(g, http.MethodGet, "/internal", "")
	zhtest.AssertEqual(t, http.StatusUnauthorized, rec.Code)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/internal", nil)
	req.Header.Set("X-API-Key", "wrong")
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	zhtest.AssertEqual(t, http.StatusUnauthorized, rec.Code)

	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/internal", nil)
	req.Header.Set("X-API-Key", "secret-key")
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "api_key", rec.Header().Get("Echo-X-Auth-Type"))
	// The key authenticates the client but must not reach the upstream.
	zhtest.AssertEqual(t, "", rec.Header().Get("Echo-X-API-Key"))
}

func TestJWTAuthForwardsIdentity(t *testing.T) {
	up, _ := newUpstream(t, "secure", http.StatusOK)
	const secret = "test-secret-at-least-32-bytes-long"
	g := newGateway(t, config.RouteConfig{
		Name:      "secure",
		Path:      "/secure",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
		Auth: config.AuthConfig{
			Type: "jwt",
			JWT:  config.JWTConfig{Secret: secret},
		},
	})

	rec := serve(g, http.MethodGet, "/secure", "")
	zhtest.AssertEqual(t, http.StatusUnauthorized, rec.Code)

	store := jwtauth.NewHS256Store([]byte(secret), jwtauth.HS256Config{})
	token, err := store.Generate(context.Background(), map[string]any{
		"sub":   "user-1",
		"scope": "read write",
	}, jwtauth.AccessToken, time.Minute)
	zhtest.AssertNoError(t, err)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/secure", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, req)

	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "user-1", rec.Header().Get("Echo-X-User-ID"))
	zhtest.AssertEqual(t, "read write", rec.Header().Get("Echo-X-Scopes"))
	zhtest.AssertEqual(t, "jwt", rec.Header().Get("Echo-X-Auth-Type"))
}

func TestClientIdentityHeadersAreStripped(t *testing.T) {
	up, _ := newUpstream(t, "users", http.StatusOK)
	g := newGateway(t, config.RouteConfig{
		Name:      "users",
		Path:      "/users",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
	})

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/users", nil)
	req.Header.Set("X-User-ID", "attacker")
	req.Header.Set("X-Scopes", "admin")
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)

	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "", rec.Header().Get("Echo-X-User-ID"))
	zhtest.AssertEqual(t, "", rec.Header().Get("Echo-X-Scopes"))
}

func TestStatusReportsUpstreamHealth(t *testing.T) {
	healthy, _ := newUpstream(t, "healthy", http.StatusOK)
	unhealthy, _ := newUpstream(t, "unhealthy", http.StatusInternalServerError)

	g := newGateway(t, config.RouteConfig{
		Name: "users",
		Path: "/users",
		Upstreams: []config.UpstreamConfig{
			upstream(healthy.URL),
			upstream(unhealthy.URL),
		},
		HealthCheck: config.HealthCheckConfig{Path: "/health", Timeout: time.Second},
	})

	statuses := g.Status(context.Background())
	zhtest.AssertEqual(t, 1, len(statuses))
	zhtest.AssertTrue(t, statuses[0].Healthy)
	zhtest.AssertTrue(t, statuses[0].Upstreams[0].Healthy)
	zhtest.AssertFalse(t, statuses[0].Upstreams[1].Healthy)
}

func TestStatusUnhealthyWhenAllUpstreamsDown(t *testing.T) {
	up, _ := newUpstream(t, "down", http.StatusOK)
	up.Close()

	g := newGateway(t, config.RouteConfig{
		Name:        "users",
		Path:        "/users",
		Upstreams:   []config.UpstreamConfig{upstream(up.URL)},
		HealthCheck: config.HealthCheckConfig{Path: "/health", Timeout: time.Second},
	})

	statuses := g.Status(context.Background())
	zhtest.AssertEqual(t, 1, len(statuses))
	zhtest.AssertFalse(t, statuses[0].Healthy)
}

func TestSSEPassthrough(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		zhtest.AssertTrue(t, ok)
		_, _ = io.WriteString(w, "data: one\n\n")
		flusher.Flush()
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(w, "data: two\n\n")
		flusher.Flush()
	}))
	t.Cleanup(up.Close)

	g := newGateway(t, config.RouteConfig{
		Name:      "events",
		Path:      "/events",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
	})
	ts := httptest.NewServer(g)
	t.Cleanup(ts.Close)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/events", nil)
	zhtest.AssertNoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	zhtest.AssertNoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	zhtest.AssertNoError(t, err)
	zhtest.AssertTrue(t, strings.Contains(string(body), "data: one"))
	zhtest.AssertTrue(t, strings.Contains(string(body), "data: two"))
}

func TestWebSocketPassthrough(t *testing.T) {
	upgrader := websocket.Upgrader{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			messageType, message, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := conn.WriteMessage(messageType, message); err != nil {
				return
			}
		}
	}))
	t.Cleanup(up.Close)

	g := newGateway(t, config.RouteConfig{
		Name:      "ws",
		Path:      "/ws",
		Upstreams: []config.UpstreamConfig{upstream(up.URL)},
	})
	ts := httptest.NewServer(g)
	t.Cleanup(ts.Close)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	// On a successful dial gorilla replaces the handshake body with an empty
	// reader, so closing it does not affect the connection.
	if resp != nil {
		_ = resp.Body.Close()
	}
	zhtest.AssertNoError(t, err)
	defer func() { _ = conn.Close() }()

	zhtest.AssertNoError(t, conn.WriteMessage(websocket.TextMessage, []byte("hello")))
	_, message, err := conn.ReadMessage()
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, "hello", string(message))
}

func TestCloseIsIdempotent(t *testing.T) {
	up, _ := newUpstream(t, "users", http.StatusOK)
	g := newGateway(t, config.RouteConfig{Name: "users", Path: "/users", Upstreams: []config.UpstreamConfig{upstream(up.URL)}})

	g.Close()
	g.Close()
}
