package httpclient_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpclient"
)

func TestClientRetry(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("succeedsWithoutRetry", func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"status":1}`)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithBackoff(time.Millisecond, 5*time.Millisecond),
			)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("payload=ok"))
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, int32(1), attempts.Load())
		})

		t.Run("retriesTransient5xxAndReplaysBody", func(t *testing.T) {
			var attempts atomic.Int32
			var bodies []string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				bodies = append(bodies, string(raw))

				n := attempts.Add(1)
				if n == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if n == 2 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(3),
				httpclient.WithBackoff(time.Millisecond, 5*time.Millisecond),
				httpclient.WithJitterFunc(func(d time.Duration) time.Duration { return d }),
			)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("message=hello"))
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, int32(3), attempts.Load())
			assert.Equal(t, []string{"message=hello", "message=hello", "message=hello"}, bodies)
		})

		t.Run("retries429RespectingRetryAfter", func(t *testing.T) {
			var attempts atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if attempts.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(2),
				httpclient.WithBackoff(5*time.Second, 10*time.Second),
			)

			start := time.Now()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("ok"))
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, int32(2), attempts.Load())
			assert.Less(t, time.Since(start), time.Second, "Retry-After: 0 should bypass long backoff")
		})

		t.Run("newFromEnv", func(t *testing.T) {
			t.Setenv("HTTP_CLIENT_TIMEOUT", "5s")
			t.Setenv("HTTP_MAX_RETRIES", "2")
			t.Setenv("HTTP_RETRY_BASE_DELAY", "10ms")
			t.Setenv("HTTP_RETRY_MAX_DELAY", "100ms")

			client, err := httpclient.NewFromEnv()
			require.NoError(t, err)
			assert.Equal(t, 5*time.Second, client.Timeout)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("doesNotRetry400", func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusBadRequest)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(3),
				httpclient.WithBackoff(time.Millisecond, 5*time.Millisecond),
			)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("bad"))
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Equal(t, int32(1), attempts.Load())
		})

		t.Run("exhaustsMaxRetriesOn500", func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(2),
				httpclient.WithBackoff(time.Millisecond, 5*time.Millisecond),
			)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("fail"))
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			assert.Equal(t, int32(3), attempts.Load())
		})

		t.Run("stopsImmediatelyOnCanceledContextDuringBackoff", func(t *testing.T) {
			var attempts atomic.Int32
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				go func() {
					time.Sleep(15 * time.Millisecond)
					cancel()
				}()
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(3),
				httpclient.WithBackoff(5*time.Second, 10*time.Second),
				httpclient.WithJitterFunc(func(d time.Duration) time.Duration { return d }),
			)

			start := time.Now()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("cancel"))
			require.NoError(t, err)

			_, err = client.Do(req)
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, int32(1), attempts.Load())
			assert.Less(t, time.Since(start), time.Second)
		})

		t.Run("doesNotRetryNonReplayableBody", func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(3),
				httpclient.WithBackoff(time.Millisecond, 5*time.Millisecond),
			)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, io.NopCloser(strings.NewReader("stream")))
			require.NoError(t, err)
			req.GetBody = nil

			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			assert.Equal(t, int32(1), attempts.Load())
		})

		t.Run("invalidEnvConfig", func(t *testing.T) {
			t.Setenv("HTTP_MAX_RETRIES", "-1")

			_, err := httpclient.NewFromEnv()
			require.Error(t, err)
		})
	})
}
