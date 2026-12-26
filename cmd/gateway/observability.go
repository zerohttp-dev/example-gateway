package main

import (
	"context"

	otelstack "go.zerohttp.dev/contrib/observability/otel/v2"

	"go.zerohttp.dev/example-gateway/internal/config"
)

// setupObservability wires structured logging and the optional OpenTelemetry
// logs, metrics, and traces pipelines. Without otel.enabled, logs still go to
// stdout as JSON with trace fields when a request has an active span, and no
// external exporters are created.
func setupObservability(ctx context.Context, cfg *config.Config) (*otelstack.Stack, error) {
	return otelstack.New(ctx, otelstack.Config{
		Enabled:        cfg.OTel.Enabled,
		ServiceName:    cfg.OTel.ServiceName,
		Protocol:       cfg.OTel.Protocol,
		Endpoint:       cfg.OTel.Endpoint,
		Insecure:       cfg.OTel.Insecure,
		ExportInterval: cfg.OTel.ExportInterval,
	})
}
