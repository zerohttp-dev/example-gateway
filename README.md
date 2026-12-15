# zerohttp-example-gateway

[![CI](https://github.com/zerohttp-dev/example-gateway/actions/workflows/test.yaml/badge.svg)](https://github.com/zerohttp-dev/example-gateway/actions/workflows/test.yaml)
[![Coverage Status](https://coveralls.io/repos/github/zerohttp-dev/example-gateway/badge.svg?branch=master)](https://coveralls.io/github/zerohttp-dev/example-gateway?branch=master)

An API gateway example built with [zerohttp](https://github.com/zerohttp-dev/zerohttp). It routes requests to upstream pools and composes authentication, traffic, resilience, and observability policies around each route.

## What it demonstrates

- Config-driven host/path routing with per-route upstream pools
- Weighted traffic splitting for canary rollouts
- Per-route JWT (HS256 shared secret or ES256 JWKS) and API-key authentication, with identity headers forwarded upstream
- Load balancing (round-robin, random, least connections) and upstream health checks
- Per-route timeouts, circuit breaking, rate limiting, path rewrites, and header policies
- Adaptive load shedding
- OpenTelemetry tracing (gateway → upstream) and Prometheus metrics, including per-route upstream latency
- `/readyz` that reports ready only when every route has a healthy upstream
- Graceful shutdown and a distroless container image

## Architecture

```
client ──► gateway (zerohttp)
              ├── /users  ──► weighted upstream pool: auth + LB + health + timeout + breaker + rate limit
              ├── /orders ──► upstream pool
              ├── /internal ──► API-key protected route
              └── /livez, /readyz, /startupz, :9090/metrics
```

## Quick start

While zerohttp v2 is unreleased, clone `zerohttp`, `config`, and `contrib` next
to this repository and run `make workspace` before the Go targets. Set
`ZEROHTTP_DIR`, `CONFIG_DIR`, and `CONTRIB_DIR` to use different locations.

Run two demo upstreams and the gateway:

```bash
# terminal 1
go run ./cmd/upstream --bind-addr :8081 --name upstream-a

# terminal 2
go run ./cmd/upstream --bind-addr :8082 --name upstream-b

# terminal 3
go run ./cmd/gateway --config config.example.toml
```

```bash
curl -s localhost:8080/users/1
# {"method":"GET","path":"/users/1","query":"","upstream":"upstream-a","identity":{...}}

curl -si localhost:8080/users/2 | head -5      # X-Gateway-Route: users
curl -si localhost:8080/nope                   # 404 problem detail
curl -s localhost:8080/readyz                  # readiness with per-upstream status
curl -s -H 'X-API-Key: REPLACE_WITH_A_RANDOM_API_KEY' localhost:8080/internal
# {"identity":{"user_id":"","scopes":"","auth_type":"api_key"},...}
curl -si localhost:8080/internal               # 401 without the key
```

`config.example.toml` ships a placeholder API key so the internal route works
in local demos. Replace it with a random value before exposing the gateway.

Demo the resilience policies with the upstream's query parameters:

```bash
# Request timeout (route timeout is 5s in config.example.toml)
curl -si 'localhost:8080/users?delay=6s'

# Simulated upstream failures; the circuit breaker opens after 5
curl -si 'localhost:8080/users?fail=1'
curl -si 'localhost:8080/users?fail=1'         # 503 once the breaker is open
```

## Authentication

- **API keys:** set `auth.type: api_key` and one or more `auth.api_key.keys`. The gateway compares keys in constant time, strips the key before proxying, and sets `X-Auth-Type: api_key`.
- **JWT:** set `auth.type: jwt` with either an HS256 `secret` or a `jwks_file` containing ES256 public keys. Valid tokens forward `X-User-ID` from `sub`, `X-Scopes` from `scope`, and `X-Auth-Type: jwt`.
- Routes without auth still have client-supplied `X-User-ID`, `X-Scopes`, and `X-Auth-Type` stripped, so upstreams can trust only gateway-set identity headers.

## Configuration

Configuration is TOML. The file is selected by `--config`, then `GATEWAY_CONFIG`, then a `config.toml` searched in `.`, `/etc/gateway/`, and `$HOME/.config/gateway`. Explicit paths require a `.toml` file. See [`config.example.toml`](config.example.toml). Routes are matched in order. `path` is a prefix on segment boundaries (`/users` matches `/users` and `/users/123`, but not `/users-admin`), and an optional `host` scopes a route to a hostname.

| Key | Description | Default |
|---|---|---|
| `server.bind_addr` | HTTP listen address | `:8080` |
| `server.shutdown_timeout` | Graceful shutdown timeout | `30s` |
| `metrics.addr` | Prometheus listener; loopback by default | `127.0.0.1:9090` |
| `tracer.enabled` | Enable OTLP tracing | `false` |
| `tracer.service_name` | OpenTelemetry service name | `gateway` |
| `tracer.endpoint` | OTLP gRPC endpoint | `localhost:4317` |
| `gateway.load_shedding.*` | Adaptive load shedding | enabled |
| `routes[].upstreams[].url` | Upstream base URL | required |
| `routes[].upstreams[].weight` | Relative traffic weight | `1` |
| `routes[].load_balancer` | `round_robin`, `random`, `least_connections` | `round_robin` |
| `routes[].strip_prefix` / `add_prefix` | Path adjustments before proxying | none |
| `routes[].rewrites` | Glob path rewrite rules | none |
| `routes[].set_headers` / `remove_headers` | Headers applied to upstream requests | none |
| `routes[].timeout` | Per-request timeout (`504` on expiry) | `30s` |
| `routes[].health_check` | Upstream health check interval/timeout/path | `10s` / `2s` / `/health` |
| `routes[].rate_limit` | Per-route in-memory rate limit | disabled; `100/m` when enabled |
| `routes[].circuit_breaker` | Per-route circuit breaker | disabled; 5 failures / 30s / 3 successes when enabled |
| `routes[].auth` | `none`, `jwt`, or `api_key` | `none` |
| `routes[].auth.api_key.keys` | Static API keys; use random values, not the shipped placeholder | required for `api_key` |
| `routes[].auth.jwt.secret` | HS256 shared secret, at least 32 bytes; keep it out of version control | - |

Configuration priority: flags > `GATEWAY_*` environment variables > config file > defaults. Routes are defined in the config file, so route-level keys are set there.

Weights are implemented by repeating upstream entries in the proxy's selection pool (capped at 100 entries). With `round_robin`, a 9/1 split sends exactly 90% to the heavy upstream.

## Production settings

- Keep `metrics.addr` on loopback, or expose it only to a trusted scraper on a private network. Do not publish the metrics port to the internet.
- Replace the placeholder API key in `config.example.toml` and `config.docker.toml` with a random value. Treat API keys and JWT secrets as credentials: render them at deploy time from a secret manager, and never commit real values.
- The bundled configs serve plain HTTP. Terminate TLS at the gateway or in front of it, and keep the admin and observability surfaces off untrusted networks.

## Docker

```bash
docker compose up --build
curl -s localhost:8080/users/1
```

The image builds both the gateway and the demo upstream. Compose runs one gateway, two upstreams, and Jaeger with tracing enabled; the UI is at http://localhost:16686.

Metrics bind to loopback inside the container and are not published. To scrape them from the host, set `GATEWAY_METRICS_ADDR=0.0.0.0:9090` for the container and publish port `9090` in `docker-compose.yml`; only do that on a trusted network.

While zerohttp v2 is unreleased, the image needs the local checkouts inside the
build context. Clone `zerohttp`, `config`, and `contrib` into `.deps/`
(`.deps/zerohttp`, `.deps/config`, `.deps/contrib`), then generate the
workspace with relative paths before building:

```bash
make workspace ZEROHTTP_DIR=./.deps/zerohttp CONFIG_DIR=./.deps/config CONTRIB_DIR=./.deps/contrib
docker compose up --build
```

## Observability

- `/livez`, `/readyz`, `/startupz`: health endpoints; `/readyz` probes every upstream health endpoint
- `:9090/metrics`: Prometheus metrics:
  - `gateway_requests_total{route}`
  - `gateway_upstream_requests_total{route,upstream,result}`
  - `gateway_upstream_duration_seconds{route,upstream}` histogram
  - load shedding metrics from zerohttp: `loadshed_admitted_total`,
    `loadshed_rejected_total`, `loadshed_limit`, `loadshed_in_flight`, and more
  - zerohttp's default middleware metrics
- OpenTelemetry spans for inbound requests, with `traceparent` propagated to upstreams

## Notes

- Rate limits are per gateway instance and in memory. For a fleet, use the Redis store from [zerohttp-dev/contrib](https://github.com/zerohttp-dev/contrib) (`middleware/ratelimit`).
- This example serves plain HTTP; terminate TLS at the gateway or in front of it.
- Upstream health checks remove failing backends from rotation, but in-flight requests are not retried.
- JWT JWKS validation is ES256-only; HS256 is available for self-contained setups.
- The demo upstream's `fail=1` and `delay=...` query parameters exist only to demonstrate the gateway policies.
