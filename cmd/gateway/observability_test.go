package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"go.zerohttp.dev/zerohttp/v2/zhtest"
	"google.golang.org/grpc"

	"go.zerohttp.dev/example-gateway/internal/config"
)

func TestSetupObservabilityDisabled(t *testing.T) {
	obs, shutdown, err := setupObservability(context.Background(), &config.Config{})
	zhtest.AssertNoError(t, err)
	zhtest.AssertNil(t, shutdown)
	zhtest.AssertNotNil(t, obs.logger)
	zhtest.AssertNil(t, obs.tracer)
	zhtest.AssertNil(t, obs.observer)
	zhtest.AssertNil(t, obs.registry)
}

func TestSetupObservabilityInvalidConfig(t *testing.T) {
	cfg := config.Default()
	cfg.OTel.Enabled = true
	cfg.OTel.ServiceName = ""

	_, _, err := setupObservability(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected configuration error")
	}
}

func TestSetupObservabilityUnsupportedProtocol(t *testing.T) {
	cfg := config.Default()
	cfg.OTel.Enabled = true
	cfg.OTel.Protocol = "udp"

	_, _, err := setupObservability(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected unsupported protocol error")
	}
}

func TestSetupObservabilityHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	cfg := config.Default()
	cfg.OTel.Enabled = true
	cfg.OTel.Protocol = "http"
	cfg.OTel.Endpoint = strings.TrimPrefix(server.URL, "http://")
	cfg.OTel.ExportInterval = 100 * time.Millisecond
	cfg.OTel.Insecure = true

	obs, shutdown, err := setupObservability(context.Background(), cfg)
	zhtest.AssertNoError(t, err)
	zhtest.AssertNotNil(t, obs.tracer)
	zhtest.AssertNotNil(t, obs.observer)
	zhtest.AssertNotNil(t, obs.registry)
	zhtest.AssertNotNil(t, shutdown)
	zhtest.AssertNoError(t, shutdown())
}

type otlpCollector struct {
	mu      sync.Mutex
	metrics []*metricspb.ExportMetricsServiceRequest
	logs    []*logspb.ExportLogsServiceRequest
	traces  []*tracepb.ExportTraceServiceRequest
}

type otlpMetricsServer struct {
	metricspb.UnimplementedMetricsServiceServer
	collector *otlpCollector
}

func (s *otlpMetricsServer) Export(_ context.Context, req *metricspb.ExportMetricsServiceRequest) (*metricspb.ExportMetricsServiceResponse, error) {
	s.collector.mu.Lock()
	s.collector.metrics = append(s.collector.metrics, req)
	s.collector.mu.Unlock()
	return &metricspb.ExportMetricsServiceResponse{}, nil
}

type otlpLogsServer struct {
	logspb.UnimplementedLogsServiceServer
	collector *otlpCollector
}

func (s *otlpLogsServer) Export(_ context.Context, req *logspb.ExportLogsServiceRequest) (*logspb.ExportLogsServiceResponse, error) {
	s.collector.mu.Lock()
	s.collector.logs = append(s.collector.logs, req)
	s.collector.mu.Unlock()
	return &logspb.ExportLogsServiceResponse{}, nil
}

type otlpTracesServer struct {
	tracepb.UnimplementedTraceServiceServer
	collector *otlpCollector
}

func (s *otlpTracesServer) Export(_ context.Context, req *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	s.collector.mu.Lock()
	s.collector.traces = append(s.collector.traces, req)
	s.collector.mu.Unlock()
	return &tracepb.ExportTraceServiceResponse{}, nil
}

func startOTLPCollector(t *testing.T) (string, *otlpCollector) {
	t.Helper()
	var lc net.ListenConfig
	lis, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	zhtest.AssertNoError(t, err)
	collector := &otlpCollector{}
	srv := grpc.NewServer()
	metricspb.RegisterMetricsServiceServer(srv, &otlpMetricsServer{collector: collector})
	logspb.RegisterLogsServiceServer(srv, &otlpLogsServer{collector: collector})
	tracepb.RegisterTraceServiceServer(srv, &otlpTracesServer{collector: collector})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return lis.Addr().String(), collector
}

func TestObservabilityPipeline(t *testing.T) {
	endpoint, collector := startOTLPCollector(t)
	cfg := config.Default()
	cfg.OTel.Enabled = true
	cfg.OTel.Endpoint = endpoint
	cfg.OTel.Insecure = true
	cfg.OTel.ExportInterval = 100 * time.Millisecond

	obs, shutdown, err := setupObservability(context.Background(), cfg)
	zhtest.AssertNoError(t, err)
	zhtest.AssertNotNil(t, shutdown)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	app := newApp(cfg, newTestGateway(t, upstream.URL), obs)
	ts := httptest.NewServer(app)
	t.Cleanup(ts.Close)

	resp, err := http.DefaultClient.Do(mustRequest(t, http.MethodGet, ts.URL+"/api/users"))
	zhtest.AssertNoError(t, err)
	zhtest.AssertEqual(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	zhtest.AssertNoError(t, shutdown())

	collector.mu.Lock()
	defer collector.mu.Unlock()

	instanceIDs := make(map[string]bool)
	spanTraceIDs := make(map[string]bool)
	for _, req := range collector.traces {
		for _, rs := range req.ResourceSpans {
			instanceIDs[resourceAttrValue(rs.Resource.GetAttributes(), "service.instance.id")] = true
			for _, ss := range rs.ScopeSpans {
				for _, span := range ss.Spans {
					spanTraceIDs[string(span.TraceId)] = true
				}
			}
		}
	}
	if len(spanTraceIDs) == 0 {
		t.Fatal("expected exported trace")
	}

	metricNames := make(map[string]bool)
	for _, req := range collector.metrics {
		for _, rm := range req.ResourceMetrics {
			instanceIDs[resourceAttrValue(rm.Resource.GetAttributes(), "service.instance.id")] = true
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					metricNames[m.Name] = true
				}
			}
		}
	}
	if !metricNames["http.server.request.duration"] {
		t.Fatalf("exported metrics = %v, want http.server.request.duration", metricNames)
	}
	if !metricNames["gateway_requests_total"] {
		t.Fatalf("exported metrics = %v, want gateway_requests_total", metricNames)
	}
	if !metricNames["loadshed_admitted_total"] {
		t.Fatalf("exported metrics = %v, want loadshed_admitted_total", metricNames)
	}

	correlatedLog := false
	for _, req := range collector.logs {
		for _, rl := range req.ResourceLogs {
			instanceIDs[resourceAttrValue(rl.Resource.GetAttributes(), "service.instance.id")] = true
			for _, sl := range rl.ScopeLogs {
				for _, record := range sl.LogRecords {
					if spanTraceIDs[string(record.TraceId)] {
						correlatedLog = true
					}
				}
			}
		}
	}
	if !correlatedLog {
		t.Fatal("expected exported log record correlated with exported trace")
	}

	wantInstanceID := instanceID()
	if len(instanceIDs) != 1 || !instanceIDs[wantInstanceID] {
		t.Fatalf("exported service.instance.id values = %v, want only %q", instanceIDs, wantInstanceID)
	}
}

func resourceAttrValue(attrs []*commonpb.KeyValue, key string) string {
	for _, attr := range attrs {
		if attr.Key == key {
			return attr.Value.GetStringValue()
		}
	}
	return ""
}
