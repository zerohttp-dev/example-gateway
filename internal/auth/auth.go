// Package auth builds the per-route authentication middleware used by the
// gateway.
package auth

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	zcjwtauth "go.zerohttp.dev/contrib/middleware/jwtauth/jwx/v2"
	zh "go.zerohttp.dev/zerohttp/v2"
	"go.zerohttp.dev/zerohttp/v2/middleware/jwtauth"

	"go.zerohttp.dev/example-gateway/internal/config"
)

const (
	headerUserID   = "X-User-ID"
	headerScopes   = "X-Scopes"
	headerAuthType = "X-Auth-Type"
)

// Sanitize strips identity headers supplied by clients. It must run before
// authentication so upstreams can trust only headers the gateway sets.
func Sanitize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(headerUserID)
		r.Header.Del(headerScopes)
		r.Header.Del(headerAuthType)
		next.ServeHTTP(w, r)
	})
}

// New returns the authentication middleware for a route, or nil when the route
// has no authentication.
func New(cfg config.AuthConfig) (func(http.Handler) http.Handler, error) {
	switch cfg.Type {
	case "", "none":
		return nil, nil //nolint:nilnil // nil middleware and nil error mean authentication is disabled
	case "jwt":
		return newJWT(cfg.JWT)
	case "api_key":
		return newAPIKey(cfg.APIKey), nil
	default:
		return nil, fmt.Errorf("unsupported auth type %q", cfg.Type)
	}
}

func newJWT(cfg config.JWTConfig) (func(http.Handler) http.Handler, error) {
	var store jwtauth.Store

	switch {
	case cfg.Secret != "":
		store = jwtauth.NewHS256Store([]byte(cfg.Secret), jwtauth.HS256Config{})
	case cfg.JWKSFile != "":
		keySet, err := loadJWKS(cfg.JWKSFile)
		if err != nil {
			return nil, err
		}
		tokenStore, err := zcjwtauth.NewTokenStore(zcjwtauth.Config{
			KeySet:    keySet,
			Algorithm: jwa.ES256(),
			Storage:   noopStorage{},
		})
		if err != nil {
			return nil, err
		}
		store = tokenStore
	default:
		return nil, fmt.Errorf("jwt auth requires secret or jwks_file")
	}

	middleware := jwtauth.New(jwtauth.Config{
		Store:          store,
		RequiredClaims: cfg.RequiredClaims,
	})

	return func(next http.Handler) http.Handler {
		identity := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims := jwtauth.GetClaims(r)
			if subject := claims.Subject(); subject != "" {
				r.Header.Set(headerUserID, subject)
			}
			if scopes := claims.Scopes(); len(scopes) > 0 {
				r.Header.Set(headerScopes, strings.Join(scopes, " "))
			}
			r.Header.Set(headerAuthType, "jwt")
			next.ServeHTTP(w, r)
		})
		return middleware(identity)
	}, nil
}

func newAPIKey(cfg config.APIKeyConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get(cfg.Header)
			if key == "" || !matchesAny(key, cfg.Keys) {
				_ = zh.NewProblemDetail(http.StatusUnauthorized, "invalid API key").Render(w)
				return
			}
			r.Header.Set(headerAuthType, "api_key")
			next.ServeHTTP(w, r)
		})
	}
}

// matchesAny compares the key against every configured value in constant time
// so a wrong key does not reveal how many keys are configured.
func matchesAny(got string, keys []string) bool {
	var match int
	for _, key := range keys {
		match |= subtle.ConstantTimeCompare([]byte(got), []byte(key))
	}
	return match == 1
}

func loadJWKS(path string) (jwk.Set, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read jwks file %q: %w", path, err)
	}
	keySet, err := jwk.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse jwks file %q: %w", path, err)
	}
	if keySet.Len() == 0 {
		return nil, fmt.Errorf("jwks file %q contains no keys", path)
	}
	return keySet, nil
}

// noopStorage satisfies the token store's storage requirement for
// validation-only use, where revocation state is not needed.
type noopStorage struct{}

func (noopStorage) Get(context.Context, string) ([]byte, bool, error) { return nil, false, nil }

func (noopStorage) Set(context.Context, string, []byte, time.Duration) error { return nil }

func (noopStorage) Delete(context.Context, string) error { return nil }

func (noopStorage) Claim(context.Context, string, []byte, time.Duration) (bool, error) {
	return false, nil
}

func (noopStorage) Close() error { return nil }
