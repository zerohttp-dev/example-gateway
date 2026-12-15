package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"
	"go.zerohttp.dev/zerohttp/v2/zhtest"

	"go.zerohttp.dev/example-gateway/internal/config"
)

func TestJWTWithJWKS(t *testing.T) {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	zhtest.AssertNoError(t, err)

	key, err := jwk.Import(privateKey)
	zhtest.AssertNoError(t, err)
	zhtest.AssertNoError(t, key.Set(jwk.KeyIDKey, "test-key"))
	zhtest.AssertNoError(t, key.Set(jwk.AlgorithmKey, jwa.ES256()))

	publicKey, err := jwk.PublicKeyOf(key)
	zhtest.AssertNoError(t, err)

	keySet := jwk.NewSet()
	zhtest.AssertNoError(t, keySet.AddKey(publicKey))
	data, err := json.Marshal(keySet)
	zhtest.AssertNoError(t, err)

	path := filepath.Join(t.TempDir(), "jwks.json")
	zhtest.AssertNoError(t, os.WriteFile(path, data, 0o600))

	middleware, err := New(config.AuthConfig{
		Type: "jwt",
		JWT:  config.JWTConfig{JWKSFile: path, RequiredClaims: []string{"sub"}},
	})
	zhtest.AssertNoError(t, err)

	var gotUser, gotScopes, gotAuthType string
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser = r.Header.Get("X-User-ID")
		gotScopes = r.Header.Get("X-Scopes")
		gotAuthType = r.Header.Get("X-Auth-Type")
		w.WriteHeader(http.StatusOK)
	}))

	token, err := jwt.NewBuilder().
		Subject("user-1").
		Claim("scope", "read write").
		Expiration(time.Now().Add(time.Minute)).
		Build()
	zhtest.AssertNoError(t, err)
	signed, err := jwt.Sign(token, jwt.WithKey(jwa.ES256(), key))
	zhtest.AssertNoError(t, err)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+string(signed))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEqual(t, "user-1", gotUser)
	zhtest.AssertEqual(t, "read write", gotScopes)
	zhtest.AssertEqual(t, "jwt", gotAuthType)
}

func TestJWTRejectsMissingToken(t *testing.T) {
	middleware, err := New(config.AuthConfig{
		Type: "jwt",
		JWT:  config.JWTConfig{Secret: "test-secret-at-least-32-bytes-long"},
	})
	zhtest.AssertNoError(t, err)

	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))

	zhtest.AssertEqual(t, http.StatusUnauthorized, rec.Code)
}

func TestAPIKey(t *testing.T) {
	middleware, err := New(config.AuthConfig{
		Type:   "api_key",
		APIKey: config.APIKeyConfig{Header: "X-API-Key", Keys: []string{"one", "two"}},
	})
	zhtest.AssertNoError(t, err)

	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for _, key := range []string{"one", "two"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		req.Header.Set("X-API-Key", key)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "wrong")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	zhtest.AssertEqual(t, http.StatusUnauthorized, rec.Code)
}

func TestSanitize(t *testing.T) {
	var gotUser, gotScopes, gotAuthType string
	handler := Sanitize(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser = r.Header.Get(headerUserID)
		gotScopes = r.Header.Get(headerScopes)
		gotAuthType = r.Header.Get(headerAuthType)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.Header.Set(headerUserID, "spoofed")
	req.Header.Set(headerScopes, "admin")
	req.Header.Set(headerAuthType, "jwt")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	zhtest.AssertEqual(t, http.StatusOK, rec.Code)
	zhtest.AssertEmpty(t, gotUser)
	zhtest.AssertEmpty(t, gotScopes)
	zhtest.AssertEmpty(t, gotAuthType)
}

func TestNewNoAuth(t *testing.T) {
	for _, authType := range []string{"", "none"} {
		middleware, err := New(config.AuthConfig{Type: authType})
		zhtest.AssertNoError(t, err)
		zhtest.AssertNil(t, middleware)
	}
}

func TestNewUnsupportedType(t *testing.T) {
	_, err := New(config.AuthConfig{Type: "unsupported"})
	if err == nil {
		t.Fatal("expected unsupported auth type error")
	}
}

func TestNewJWTMissingConfig(t *testing.T) {
	_, err := New(config.AuthConfig{Type: "jwt"})
	if err == nil {
		t.Fatal("expected missing JWT configuration error")
	}
}

func TestNewJWTInvalidJWKSFile(t *testing.T) {
	_, err := New(config.AuthConfig{
		Type: "jwt",
		JWT:  config.JWTConfig{JWKSFile: filepath.Join(t.TempDir(), "missing.json")},
	})
	if err == nil {
		t.Fatal("expected JWKS read error")
	}
}

func TestLoadJWKSErrors(t *testing.T) {
	tests := map[string]string{
		"invalid json": "not json",
		"empty set":    `{"keys":[]}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "jwks.json")
			zhtest.AssertNoError(t, os.WriteFile(path, []byte(content), 0o600))
			if _, err := loadJWKS(path); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestNoopStorage(t *testing.T) {
	storage := noopStorage{}
	ctx := context.Background()

	_, ok, err := storage.Get(ctx, "key")
	zhtest.AssertNoError(t, err)
	zhtest.AssertFalse(t, ok)

	zhtest.AssertNoError(t, storage.Set(ctx, "key", []byte("value"), time.Minute))
	zhtest.AssertNoError(t, storage.Delete(ctx, "key"))

	claimed, err := storage.Claim(ctx, "key", []byte("value"), time.Minute)
	zhtest.AssertNoError(t, err)
	zhtest.AssertFalse(t, claimed)

	zhtest.AssertNoError(t, storage.Close())
}
