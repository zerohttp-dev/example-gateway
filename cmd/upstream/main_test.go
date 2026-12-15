package main

import (
	"net/http"
	"testing"

	"go.zerohttp.dev/zerohttp/v2/zhtest"
)

func testApp() http.Handler {
	return newApp("localhost:0", "test-upstream")
}

func TestHealth(t *testing.T) {
	w := zhtest.Serve(testApp(), zhtest.NewRequest(http.MethodGet, "/health").Build())
	zhtest.AssertWith(t, w).
		IsSuccess().
		Body("ok")
}

func TestEcho(t *testing.T) {
	req := zhtest.NewRequest(http.MethodGet, "/api/users?x=1").
		WithHeader("X-User-ID", "user-1").
		WithHeader("X-Scopes", "read write").
		WithHeader("X-Auth-Type", "jwt").
		Build()
	w := zhtest.Serve(testApp(), req)

	zhtest.AssertWith(t, w).
		IsSuccess().
		JSONPathEqual("upstream", "test-upstream").
		JSONPathEqual("method", http.MethodGet).
		JSONPathEqual("path", "/api/users").
		JSONPathEqual("query", "x=1").
		JSONPathEqual("identity.user_id", "user-1").
		JSONPathEqual("identity.scopes", "read write").
		JSONPathEqual("identity.auth_type", "jwt")
	zhtest.AssertEqual(t, "test-upstream", w.Header().Get("X-Upstream"))
}

func TestFail(t *testing.T) {
	w := zhtest.Serve(testApp(), zhtest.NewRequest(http.MethodGet, "/?fail=1").Build())
	zhtest.AssertWith(t, w).
		Status(http.StatusInternalServerError).
		IsProblemDetail().
		ProblemDetailDetail("simulated upstream failure")
}

func TestDelay(t *testing.T) {
	app := testApp()

	w := zhtest.Serve(app, zhtest.NewRequest(http.MethodGet, "/?delay=bad").Build())
	zhtest.AssertWith(t, w).Status(http.StatusBadRequest)

	w = zhtest.Serve(app, zhtest.NewRequest(http.MethodGet, "/?delay=1ms").Build())
	zhtest.AssertWith(t, w).IsSuccess()
}

func TestUnsafeMethods(t *testing.T) {
	app := testApp()
	for _, method := range []string{
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions,
	} {
		w := zhtest.Serve(app, zhtest.NewRequest(method, "/api/users").Build())
		zhtest.AssertWith(t, w).
			IsSuccess().
			JSONPathEqual("method", method)
	}
}
