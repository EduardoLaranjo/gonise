package plugintest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EduardoLaranjo/gonise/src/internal/notify"
)

// Config defines the inputs required to run the shared plugin conformance suite.
type Config struct {
	// NewPlugin constructs the plugin under test targeting endpoint (or default when empty).
	NewPlugin func(endpoint string) notify.Plugin

	// ValidURL is a syntactically valid URL for the plugin containing Secrets.
	ValidURL string

	// Secrets lists sensitive credential substrings that must never appear in errors.
	Secrets []string

	// InvalidURLs maps camelCase subtest names to malformed or missing-credential URLs
	// that Parse must reject without leaking Secrets.
	InvalidURLs map[string]string

	// UnknownParamURL optionally overrides the URL used to verify unknown query parameter
	// rejection. When empty, "?unknown_param_xyz=1" is added to ValidURL.
	UnknownParamURL string
}

// RunConformance verifies that a notification plugin obeys gonise's shared contract:
// non-empty metadata, strict query parameter validation, malformed URL rejection,
// upstream HTTP failure handling, prompt context cancellation, and zero credential leaks.
func RunConformance(t *testing.T, cfg Config) {
	t.Helper()

	require.NotNil(t, cfg.NewPlugin, "plugintest.Config.NewPlugin is required")
	require.NotEmpty(t, cfg.ValidURL, "plugintest.Config.ValidURL is required")
	require.NotEmpty(t, cfg.Secrets, "plugintest.Config.Secrets is required")

	t.Run("happyPath", func(t *testing.T) {
		t.Run("metadata", func(t *testing.T) {
			p := cfg.NewPlugin("")
			assert.NotEmpty(t, strings.TrimSpace(p.Name()))

			schemes := p.Schemes()
			require.NotEmpty(t, schemes)
			for _, scheme := range schemes {
				assert.NotEmpty(t, strings.TrimSpace(scheme))
			}

			u, err := url.Parse(cfg.ValidURL)
			require.NoError(t, err)

			target, err := p.Parse(u)
			require.NoError(t, err)
			require.NotNil(t, target)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("unknownQueryParameter", func(t *testing.T) {
			p := cfg.NewPlugin("")

			rawURL := cfg.UnknownParamURL
			if rawURL == "" {
				parsed, err := url.Parse(cfg.ValidURL)
				require.NoError(t, err)
				q := parsed.Query()
				q.Set("unknown_param_xyz", "1")
				parsed.RawQuery = q.Encode()
				rawURL = parsed.String()
			}

			u, err := url.Parse(rawURL)
			require.NoError(t, err)

			_, err = p.Parse(u)
			require.Error(t, err)
			assertNoSecrets(t, err.Error(), cfg.Secrets)
		})

		t.Run("malformedURLs", func(t *testing.T) {
			require.NotEmpty(t, cfg.InvalidURLs, "plugintest.Config.InvalidURLs is required")

			p := cfg.NewPlugin("")
			for name, rawURL := range cfg.InvalidURLs {
				t.Run(name, func(t *testing.T) {
					u, err := url.Parse(rawURL)
					require.NoError(t, err)

					_, err = p.Parse(u)
					require.Error(t, err)
					assertNoSecrets(t, err.Error(), cfg.Secrets)
				})
			}
		})

		t.Run("upstreamHTTPFailure", func(t *testing.T) {
			cases := []struct {
				name   string
				status int
				body   string
			}{
				{
					name:   "status400",
					status: http.StatusBadRequest,
					body:   `{"status":0,"errors":["invalid request"]}`,
				},
				{
					name:   "status500",
					status: http.StatusInternalServerError,
					body:   `internal server error`,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(tc.status)
						_, _ = io.WriteString(w, tc.body)
					}))
					t.Cleanup(srv.Close)

					p := cfg.NewPlugin(srv.URL)
					u, err := url.Parse(cfg.ValidURL)
					require.NoError(t, err)

					target, err := p.Parse(u)
					require.NoError(t, err)

					err = target.Send(t.Context(), notify.Message{
						Title: "Conformance Test",
						Body:  "Testing upstream error handling",
						Type:  notify.TypeFailure,
					})
					require.Error(t, err)
					assertNoSecrets(t, err.Error(), cfg.Secrets)
				})
			}
		})

		t.Run("canceledContext", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				w.WriteHeader(http.StatusRequestTimeout)
			}))
			t.Cleanup(srv.Close)

			p := cfg.NewPlugin(srv.URL)
			u, err := url.Parse(cfg.ValidURL)
			require.NoError(t, err)

			target, err := p.Parse(u)
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			start := time.Now()
			err = target.Send(ctx, notify.Message{
				Title: "Canceled",
				Body:  "Should fail immediately",
				Type:  notify.TypeInfo,
			})
			require.Error(t, err)
			assert.Less(t, time.Since(start), 2*time.Second)
			assertNoSecrets(t, err.Error(), cfg.Secrets)
		})
	})
}

func assertNoSecrets(t *testing.T, text string, secrets []string) {
	t.Helper()

	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		assert.NotContains(t, text, secret, "error leaked credential")
	}
}
