package httpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpserver"
)

type stubChecker struct {
	err error
}

func (s stubChecker) Check(_ context.Context) error {
	return s.err
}

func TestStatusHandler(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("statelessHealthy", func(t *testing.T) {
			router := chi.NewMux()
			api := httpserver.NewAPI(router, "gonise", "test")
			httpserver.RegisterStatus(api, httpserver.StatusOptions{
				StatelessEnabled: true,
			})

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil)
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)

			var got httpserver.StatusBody
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			assert.True(t, got.StatelessEnabled)
			assert.False(t, got.StatefulEnabled)
			assert.False(t, got.Degraded)
			assert.Equal(t, "admin", got.Privilege)
			assert.Equal(t, []string{"OK"}, got.Status.Details)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("checkerFailureReturns417WithErrorField", func(t *testing.T) {
			router := chi.NewMux()
			api := httpserver.NewAPI(router, "gonise", "test")
			httpserver.RegisterStatus(api, httpserver.StatusOptions{
				StatelessEnabled: true,
				Checker:          stubChecker{err: errors.New("CONFIG_PERMISSION_ISSUE")},
			})

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil)
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusExpectationFailed, rec.Code)

			var got map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			assert.Equal(t, "CONFIG_PERMISSION_ISSUE", got["error"])
		})

		t.Run("degradedReturns417", func(t *testing.T) {
			router := chi.NewMux()
			api := httpserver.NewAPI(router, "gonise", "test")
			httpserver.RegisterStatus(api, httpserver.StatusOptions{})

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/status", nil)
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusExpectationFailed, rec.Code)
		})
	})
}

func TestConfigAddr(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("defaultPort", func(t *testing.T) {
			cfg := httpserver.Config{}
			assert.Equal(t, ":8000", cfg.Addr())
		})

		t.Run("customPort", func(t *testing.T) {
			cfg := httpserver.Config{Port: "9090"}
			assert.Equal(t, ":9090", cfg.Addr())
		})

		t.Run("listenAddrOverridesPort", func(t *testing.T) {
			cfg := httpserver.Config{Port: "9090", ListenAddr: "127.0.0.1:8123"}
			assert.Equal(t, "127.0.0.1:8123", cfg.Addr())
		})
	})
}

func TestServerNew(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("newFromConfigAndGracefulShutdown", func(t *testing.T) {
			router := chi.NewMux()
			api := httpserver.NewAPI(router, "gonise", "test")
			httpserver.RegisterStatus(api, httpserver.StatusOptions{StatelessEnabled: true})

			srv := httpserver.New(httpserver.Config{
				ListenAddr:      "127.0.0.1:0",
				ShutdownTimeout: time.Second,
			}, router, slog.New(slog.NewTextHandler(io.Discard, nil)))

			ctx, cancel := context.WithCancel(t.Context())
			errCh := make(chan error, 1)
			go func() {
				errCh <- srv.Start(ctx)
			}()

			time.Sleep(25 * time.Millisecond)
			cancel()

			require.NoError(t, <-errCh)
		})

		t.Run("newFromEnv", func(t *testing.T) {
			t.Setenv("GONISE_LISTEN", "127.0.0.1:0")

			srv, err := httpserver.NewFromEnv(http.NewServeMux(), slog.New(slog.NewTextHandler(io.Discard, nil)))
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			errCh := make(chan error, 1)
			go func() {
				errCh <- srv.Start(ctx)
			}()

			time.Sleep(25 * time.Millisecond)
			cancel()

			require.NoError(t, <-errCh)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("invalidEnvConfig", func(t *testing.T) {
			t.Setenv("HTTP_READ_TIMEOUT", "not-a-duration")

			_, err := httpserver.NewFromEnv(http.NewServeMux(), nil)
			require.Error(t, err)
		})
	})
}

func TestHealthcheck(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("healthyServer", func(t *testing.T) {
			router := chi.NewMux()
			api := httpserver.NewAPI(router, "gonise", "test")
			httpserver.RegisterStatus(api, httpserver.StatusOptions{StatelessEnabled: true})

			srv := httptest.NewServer(router)
			t.Cleanup(srv.Close)

			u, err := url.Parse(srv.URL)
			require.NoError(t, err)

			err = httpserver.Healthcheck(t.Context(), u.Host)
			require.NoError(t, err)
		})

		t.Run("fromEnv", func(t *testing.T) {
			router := chi.NewMux()
			api := httpserver.NewAPI(router, "gonise", "test")
			httpserver.RegisterStatus(api, httpserver.StatusOptions{StatelessEnabled: true})

			srv := httptest.NewServer(router)
			t.Cleanup(srv.Close)

			u, err := url.Parse(srv.URL)
			require.NoError(t, err)
			t.Setenv("GONISE_LISTEN", u.Host)

			err = httpserver.HealthcheckFromEnv(t.Context())
			require.NoError(t, err)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("invalidAddress", func(t *testing.T) {
			err := httpserver.Healthcheck(t.Context(), "not-a-host-port")
			require.Error(t, err)
		})

		t.Run("invalidEnvConfig", func(t *testing.T) {
			t.Setenv("HTTP_SHUTDOWN_TIMEOUT", "bad")

			err := httpserver.HealthcheckFromEnv(t.Context())
			require.Error(t, err)
		})

		t.Run("unhealthyStatus", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusExpectationFailed)
			}))
			t.Cleanup(srv.Close)

			u, err := url.Parse(srv.URL)
			require.NoError(t, err)

			err = httpserver.Healthcheck(t.Context(), u.Host)
			require.Error(t, err)
		})
	})
}

func TestRequestLogger(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("logsWithoutQueryOrBody", func(t *testing.T) {
			var buf bytes.Buffer
			l := slog.New(slog.NewJSONHandler(&buf, nil))

			h := httpserver.RequestLogger(l)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusCreated)
			}))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify?secret=topsecret", bytes.NewBufferString("pover://secret@token"))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusCreated, rec.Code)
			assert.Contains(t, buf.String(), `"path":"/notify"`)
			assert.Contains(t, buf.String(), `"status":201`)
			assert.NotContains(t, buf.String(), "topsecret")
			assert.NotContains(t, buf.String(), "pover://")
		})
	})
}
