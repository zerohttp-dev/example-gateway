package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	zcconfig "go.zerohttp.dev/config/v2"
)

// AppName is the application name. It drives the environment prefix and the
// config file search paths.
const AppName = "gateway"

// ErrHelp is returned by Load when the user passes --help or -h.
var ErrHelp = zcconfig.ErrHelp

// Config is the gateway configuration.
type Config struct {
	Server  ServerConfig  `mapstructure:"server"`
	OTel    OTelConfig    `mapstructure:"otel"`
	Gateway GatewayConfig `mapstructure:"gateway"`
	// Healthcheck is set by the --healthcheck flag and is not read from the
	// config file.
	Healthcheck bool `mapstructure:"-"`
}

// OTelConfig holds OpenTelemetry export settings shared by logs, metrics,
// and traces.
type OTelConfig struct {
	Enabled        bool          `mapstructure:"enabled" flag:"otel-enabled" usage:"Enable OpenTelemetry logs, metrics, and traces"`
	ServiceName    string        `mapstructure:"service_name" flag:"otel-service-name" usage:"OpenTelemetry service name"`
	Protocol       string        `mapstructure:"protocol" flag:"otel-protocol" usage:"OTLP protocol (grpc or http)"`
	Endpoint       string        `mapstructure:"endpoint" flag:"otel-endpoint" usage:"OTLP collector address"`
	ExportInterval time.Duration `mapstructure:"export_interval" flag:"otel-export-interval" usage:"Telemetry export interval"`
	Insecure       bool          `mapstructure:"insecure" flag:"otel-insecure" usage:"Disable TLS for OTLP"`
}

// ServerConfig holds HTTP server configuration.
type ServerConfig struct {
	BindAddr        string        `mapstructure:"bind_addr" flag:"bind-addr" usage:"HTTP server address"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout" flag:"shutdown-timeout" usage:"Shutdown timeout"`
}

// GatewayConfig holds routing and resilience configuration.
type GatewayConfig struct {
	LoadShedding LoadSheddingConfig `mapstructure:"load_shedding"`
	Routes       []RouteConfig      `mapstructure:"routes"`
}

// LoadSheddingConfig configures adaptive load shedding.
type LoadSheddingConfig struct {
	Enabled      bool `mapstructure:"enabled" flag:"-"`
	InitialLimit int  `mapstructure:"initial_limit" flag:"-"`
	MinLimit     int  `mapstructure:"min_limit" flag:"-"`
	MaxLimit     int  `mapstructure:"max_limit" flag:"-"`
}

// RouteConfig maps a host/path to an upstream pool with per-route policies.
type RouteConfig struct {
	Name           string               `mapstructure:"name"`
	Host           string               `mapstructure:"host"`
	Path           string               `mapstructure:"path"`
	Upstreams      []UpstreamConfig     `mapstructure:"upstreams"`
	LoadBalancer   string               `mapstructure:"load_balancer"`
	StripPrefix    string               `mapstructure:"strip_prefix"`
	AddPrefix      string               `mapstructure:"add_prefix"`
	Rewrites       []RewriteConfig      `mapstructure:"rewrites"`
	SetHeaders     map[string]string    `mapstructure:"set_headers"`
	RemoveHeaders  []string             `mapstructure:"remove_headers"`
	HealthCheck    HealthCheckConfig    `mapstructure:"health_check"`
	Timeout        time.Duration        `mapstructure:"timeout"`
	RateLimit      RateLimitConfig      `mapstructure:"rate_limit"`
	CircuitBreaker CircuitBreakerConfig `mapstructure:"circuit_breaker"`
	Auth           AuthConfig           `mapstructure:"auth"`
}

// UpstreamConfig is a single upstream in a route's pool.
type UpstreamConfig struct {
	URL    string `mapstructure:"url"`
	Weight int    `mapstructure:"weight"`
}

// RewriteConfig is a path rewrite rule.
type RewriteConfig struct {
	Pattern     string `mapstructure:"pattern"`
	Replacement string `mapstructure:"replacement"`
}

// AuthConfig configures per-route authentication.
type AuthConfig struct {
	// Type is one of none, jwt, or api_key.
	Type   string       `mapstructure:"type"`
	JWT    JWTConfig    `mapstructure:"jwt"`
	APIKey APIKeyConfig `mapstructure:"api_key"`
}

// JWTConfig validates bearer tokens with either an HS256 shared secret or a
// JWKS file of public keys (ES256).
type JWTConfig struct {
	Secret         string   `mapstructure:"secret"`
	JWKSFile       string   `mapstructure:"jwks_file"`
	RequiredClaims []string `mapstructure:"required_claims"`
}

// APIKeyConfig validates a static key sent in a header.
type APIKeyConfig struct {
	Header string   `mapstructure:"header"`
	Keys   []string `mapstructure:"keys"`
}

// HealthCheckConfig configures upstream health checking.
type HealthCheckConfig struct {
	Interval time.Duration `mapstructure:"interval"`
	Timeout  time.Duration `mapstructure:"timeout"`
	Path     string        `mapstructure:"path"`
}

// RateLimitConfig configures per-route rate limiting.
type RateLimitConfig struct {
	Enabled bool          `mapstructure:"enabled"`
	Rate    int           `mapstructure:"rate"`
	Window  time.Duration `mapstructure:"window"`
}

// CircuitBreakerConfig configures the per-route circuit breaker.
type CircuitBreakerConfig struct {
	Enabled          bool          `mapstructure:"enabled"`
	FailureThreshold int           `mapstructure:"failure_threshold"`
	RecoveryTimeout  time.Duration `mapstructure:"recovery_timeout"`
	SuccessThreshold int           `mapstructure:"success_threshold"`
}

const (
	defaultBindAddr         = ":8080"
	defaultShutdownTimeout  = 30 * time.Second
	defaultOTelEndpoint     = "localhost:4317"
	defaultOTelExport       = 5 * time.Second
	defaultRouteTimeout     = 30 * time.Second
	defaultHealthInterval   = 10 * time.Second
	defaultHealthTimeout    = 2 * time.Second
	defaultHealthPath       = "/health"
	defaultRate             = 100
	defaultRateWindow       = time.Minute
	defaultFailureThreshold = 5
	defaultRecoveryTimeout  = 30 * time.Second
	defaultSuccessThreshold = 3
)

// Default returns the default configuration.
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			BindAddr:        defaultBindAddr,
			ShutdownTimeout: defaultShutdownTimeout,
		},
		OTel: OTelConfig{
			Enabled:        false,
			ServiceName:    AppName,
			Protocol:       "grpc",
			Endpoint:       defaultOTelEndpoint,
			ExportInterval: defaultOTelExport,
			Insecure:       false,
		},
		Gateway: GatewayConfig{
			LoadShedding: LoadSheddingConfig{
				Enabled:      true,
				InitialLimit: 100,
				MinLimit:     10,
				MaxLimit:     1000,
			},
		},
	}
}

// Load reads configuration from CLI flags, environment variables, and an
// optional config file. Priority: flags > env > file > defaults.
//
// Environment variables use the GATEWAY_ prefix and the dotted config path with
// dots replaced by underscores, for example GATEWAY_SERVER_BIND_ADDR.
//
// The config file is selected by --config, then GATEWAY_CONFIG, then a
// config.toml found in ., /etc/gateway/, or $HOME/.config/gateway.
func Load() (*Config, error) {
	cfg := Default()

	// The shipped config files are public templates and are commonly copied or
	// mounted with mode 0644. Production services should keep the default
	// permission check and restrict their config file.
	loader := zcconfig.New(AppName, zcconfig.WithoutConfigFilePermissionCheck())
	if err := loader.Register(cfg); err != nil {
		return nil, fmt.Errorf("register config: %w", err)
	}
	loader.FlagSet().Bool("healthcheck", false, "Check the local /livez endpoint and exit")

	if err := loader.Load(); err != nil {
		return nil, err
	}
	if err := loader.Unmarshal(cfg); err != nil {
		return nil, err
	}
	cfg.Healthcheck, _ = loader.FlagSet().GetBool("healthcheck")
	cfg.applyDefaults()

	// The healthcheck mode only needs the bind address to probe and must work
	// in containers without a gateway config file.
	if cfg.Healthcheck {
		return cfg, nil
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// applyDefaults fills in route-level defaults for values left unset.
func (c *Config) applyDefaults() {
	if c.Server.BindAddr == "" {
		c.Server.BindAddr = defaultBindAddr
	}
	if c.Server.ShutdownTimeout <= 0 {
		c.Server.ShutdownTimeout = defaultShutdownTimeout
	}
	if c.OTel.ServiceName == "" {
		c.OTel.ServiceName = AppName
	}
	if c.OTel.Protocol == "" {
		c.OTel.Protocol = "grpc"
	}
	if c.OTel.ExportInterval <= 0 {
		c.OTel.ExportInterval = defaultOTelExport
	}

	for i := range c.Gateway.Routes {
		r := &c.Gateway.Routes[i]
		for j := range r.Upstreams {
			if r.Upstreams[j].Weight <= 0 {
				r.Upstreams[j].Weight = 1
			}
		}
		if r.Auth.Type == "" {
			r.Auth.Type = "none"
		}
		if r.Auth.Type == "jwt" && len(r.Auth.JWT.RequiredClaims) == 0 {
			r.Auth.JWT.RequiredClaims = []string{"sub"}
		}
		if r.Auth.Type == "api_key" && r.Auth.APIKey.Header == "" {
			r.Auth.APIKey.Header = "X-API-Key"
		}
		if r.LoadBalancer == "" {
			r.LoadBalancer = "round_robin"
		}
		if r.Timeout <= 0 {
			r.Timeout = defaultRouteTimeout
		}
		if r.HealthCheck.Interval <= 0 {
			r.HealthCheck.Interval = defaultHealthInterval
		}
		if r.HealthCheck.Timeout <= 0 {
			r.HealthCheck.Timeout = defaultHealthTimeout
		}
		if r.HealthCheck.Path == "" {
			r.HealthCheck.Path = defaultHealthPath
		}
		if r.RateLimit.Rate <= 0 {
			r.RateLimit.Rate = defaultRate
		}
		if r.RateLimit.Window <= 0 {
			r.RateLimit.Window = defaultRateWindow
		}
		if r.CircuitBreaker.FailureThreshold <= 0 {
			r.CircuitBreaker.FailureThreshold = defaultFailureThreshold
		}
		if r.CircuitBreaker.RecoveryTimeout <= 0 {
			r.CircuitBreaker.RecoveryTimeout = defaultRecoveryTimeout
		}
		if r.CircuitBreaker.SuccessThreshold <= 0 {
			r.CircuitBreaker.SuccessThreshold = defaultSuccessThreshold
		}
	}
}

// Validate checks that the configuration is internally consistent.
func (c *Config) Validate() error {
	var errs []error

	if c.Server.BindAddr == "" {
		errs = append(errs, errors.New("server.bind_addr is required"))
	}
	if c.Server.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("server.shutdown_timeout must be positive"))
	}
	if c.OTel.Enabled && c.OTel.Endpoint == "" {
		errs = append(errs, errors.New("otel.endpoint is required when OpenTelemetry is enabled"))
	}
	if c.OTel.Enabled {
		switch strings.ToLower(strings.TrimSpace(c.OTel.Protocol)) {
		case "", "grpc", "http":
		default:
			errs = append(errs, errors.New("otel.protocol must be grpc or http"))
		}
	}

	if c.Gateway.LoadShedding.Enabled {
		limits := c.Gateway.LoadShedding
		switch {
		case limits.MinLimit <= 0 || limits.InitialLimit <= 0 || limits.MaxLimit <= 0:
			errs = append(errs, errors.New("gateway.load_shedding limits must be positive"))
		case limits.MinLimit > limits.InitialLimit || limits.InitialLimit > limits.MaxLimit:
			errs = append(errs, errors.New("gateway.load_shedding requires min_limit <= initial_limit <= max_limit"))
		}
	}

	if len(c.Gateway.Routes) == 0 {
		errs = append(errs, errors.New("gateway.routes must contain at least one route"))
	}

	names := make(map[string]struct{}, len(c.Gateway.Routes))
	type routeKey struct{ host, path string }
	seen := make(map[routeKey]struct{}, len(c.Gateway.Routes))

	for i, r := range c.Gateway.Routes {
		prefix := fmt.Sprintf("gateway.routes[%d]", i)
		if r.Name == "" {
			errs = append(errs, fmt.Errorf("%s.name is required", prefix))
		} else if _, ok := names[r.Name]; ok {
			errs = append(errs, fmt.Errorf("%s.name %q is duplicated", prefix, r.Name))
		} else {
			names[r.Name] = struct{}{}
		}

		if !strings.HasPrefix(r.Path, "/") {
			errs = append(errs, fmt.Errorf("%s.path must start with /", prefix))
		}
		if r.Host != "" && (strings.Contains(r.Host, "/") || strings.Contains(r.Host, "://")) {
			errs = append(errs, fmt.Errorf("%s.host must be a host name without scheme or path", prefix))
		}

		key := routeKey{host: strings.ToLower(r.Host), path: r.Path}
		if _, ok := seen[key]; ok {
			errs = append(errs, fmt.Errorf("%s duplicates host %q and path %q", prefix, r.Host, r.Path))
		}
		seen[key] = struct{}{}

		if len(r.Upstreams) == 0 {
			errs = append(errs, fmt.Errorf("%s.upstreams must contain at least one URL", prefix))
		}
		for _, upstream := range r.Upstreams {
			u, err := url.Parse(upstream.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errs = append(errs, fmt.Errorf("%s.upstreams contains invalid URL %q", prefix, upstream.URL))
			}
		}

		if r.AddPrefix != "" && !strings.HasPrefix(r.AddPrefix, "/") {
			errs = append(errs, fmt.Errorf("%s.add_prefix must start with /", prefix))
		}
		for _, rewrite := range r.Rewrites {
			if rewrite.Pattern == "" {
				errs = append(errs, fmt.Errorf("%s.rewrites pattern is required", prefix))
			}
		}

		switch r.Auth.Type {
		case "", "none":
		case "jwt":
			if (r.Auth.JWT.Secret == "") == (r.Auth.JWT.JWKSFile == "") {
				errs = append(errs, fmt.Errorf("%s.auth.jwt requires exactly one of secret or jwks_file", prefix))
			}
		case "api_key":
			if len(r.Auth.APIKey.Keys) == 0 {
				errs = append(errs, fmt.Errorf("%s.auth.api_key.keys must contain at least one key", prefix))
			}
			if r.Auth.APIKey.Header == "" {
				errs = append(errs, fmt.Errorf("%s.auth.api_key.header is required", prefix))
			}
		default:
			errs = append(errs, fmt.Errorf("%s.auth.type must be one of none, jwt, api_key", prefix))
		}

		switch r.LoadBalancer {
		case "round_robin", "random", "least_connections":
		default:
			errs = append(errs, fmt.Errorf("%s.load_balancer must be one of round_robin, random, least_connections", prefix))
		}

		if r.Timeout <= 0 {
			errs = append(errs, fmt.Errorf("%s.timeout must be positive", prefix))
		}
		if r.HealthCheck.Interval <= 0 || r.HealthCheck.Timeout <= 0 {
			errs = append(errs, fmt.Errorf("%s.health_check interval and timeout must be positive", prefix))
		}
		if r.RateLimit.Enabled && (r.RateLimit.Rate <= 0 || r.RateLimit.Window <= 0) {
			errs = append(errs, fmt.Errorf("%s.rate_limit rate and window must be positive", prefix))
		}
		if r.CircuitBreaker.Enabled && (r.CircuitBreaker.FailureThreshold <= 0 || r.CircuitBreaker.RecoveryTimeout <= 0) {
			errs = append(errs, fmt.Errorf("%s.circuit_breaker thresholds must be positive", prefix))
		}
	}

	return errors.Join(errs...)
}
