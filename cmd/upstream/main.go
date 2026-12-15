// Command upstream is a demo backend used to exercise the gateway's routing,
// load balancing, circuit breaker, and timeout behavior.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"time"

	zh "go.zerohttp.dev/zerohttp/v2"
)

func main() {
	bindAddr := flag.String("bind-addr", ":8081", "HTTP server address")
	name := flag.String("name", "upstream", "upstream instance name")
	flag.Parse()

	log.Fatal(newApp(*bindAddr, *name).Start(context.Background()))
}

// newApp builds the demo upstream. name identifies the instance in responses.
func newApp(bindAddr, name string) *zh.Server {
	httpServer := zh.DefaultHTTPServer()
	httpServer.Addr = bindAddr
	app := zh.New(zh.Config{
		HTTP: zh.HTTPConfig{Server: httpServer},
	})

	app.GET("/health", zh.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return zh.Render.Text(w, http.StatusOK, "ok")
	}))

	echo := zh.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		if r.URL.Query().Get("fail") == "1" {
			return zh.NewProblemDetail(http.StatusInternalServerError, "simulated upstream failure")
		}

		if raw := r.URL.Query().Get("delay"); raw != "" {
			delay, err := time.ParseDuration(raw)
			if err != nil {
				return zh.NewProblemDetail(http.StatusBadRequest, "invalid delay")
			}
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return r.Context().Err()
			}
		}

		w.Header().Set("X-Upstream", name)
		return zh.Render.JSON(w, http.StatusOK, zh.M{
			"upstream": name,
			"method":   r.Method,
			"path":     r.URL.Path,
			"query":    r.URL.RawQuery,
			"identity": zh.M{
				"user_id":   r.Header.Get("X-User-ID"),
				"scopes":    r.Header.Get("X-Scopes"),
				"auth_type": r.Header.Get("X-Auth-Type"),
			},
		})
	})

	// GET also serves HEAD.
	app.GET("/{path...}", echo)
	app.POST("/{path...}", echo)
	app.PUT("/{path...}", echo)
	app.PATCH("/{path...}", echo)
	app.DELETE("/{path...}", echo)
	app.OPTIONS("/{path...}", echo)

	return app
}
