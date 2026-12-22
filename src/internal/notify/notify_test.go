package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpserver"
	"github.com/EduardoLaranjo/gonise/src/internal/notify"
)

type stubPlugin struct {
	name    string
	schemes []string
	parseFn func(u *url.URL) (notify.Target, error)
}

func (p *stubPlugin) Name() string      { return p.name }
func (p *stubPlugin) Schemes() []string { return p.schemes }

func (p *stubPlugin) Parse(u *url.URL) (notify.Target, error) {
	return p.parseFn(u)
}

type stubTarget struct {
	sendFn func(ctx context.Context, msg notify.Message) error
}

func (t stubTarget) Send(ctx context.Context, msg notify.Message) error {
	return t.sendFn(ctx, msg)
}

func newTestRouter(t *testing.T, opts []notify.ServiceOption, plugins ...notify.Plugin) http.Handler {
	t.Helper()

	reg, err := notify.NewRegistry(plugins...)
	require.NoError(t, err)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := notify.NewService(reg, logger, opts...)

	router := chi.NewMux()
	api := httpserver.NewAPI(router, "gonise-test", "test")
	notify.RegisterHandlers(api, svc, logger)

	return router
}

func TestNewRegistry(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("registersSchemesCaseInsensitively", func(t *testing.T) {
			reg, err := notify.NewRegistry(&stubPlugin{
				name:    "Example",
				schemes: []string{"ex", "EXS"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error { return nil }}, nil
				},
			})
			require.NoError(t, err)

			targets, err := reg.ParseURLs([]string{"ex://host, exs://host"})
			require.NoError(t, err)
			require.Len(t, targets, 2)
			assert.Equal(t, "Example", targets[0].ServiceName)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("duplicateScheme", func(t *testing.T) {
			p1 := &stubPlugin{name: "A", schemes: []string{"dup"}}
			p2 := &stubPlugin{name: "B", schemes: []string{"dup"}}

			_, err := notify.NewRegistry(p1, p2)
			require.Error(t, err)
		})

		t.Run("noSchemes", func(t *testing.T) {
			p := &stubPlugin{name: "Empty"}

			_, err := notify.NewRegistry(p)
			require.Error(t, err)
		})

		t.Run("emptyName", func(t *testing.T) {
			p := &stubPlugin{name: "   ", schemes: []string{"stub"}}

			_, err := notify.NewRegistry(p)
			require.Error(t, err)
		})

		t.Run("emptyScheme", func(t *testing.T) {
			p := &stubPlugin{name: "BlankScheme", schemes: []string{""}}

			_, err := notify.NewRegistry(p)
			require.Error(t, err)
		})
	})
}

func TestSendNotificationHandler(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("acceptsStringURLs", func(t *testing.T) {
			var received []notify.Message
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, msg notify.Message) error {
						received = append(received, msg)
						return nil
					}}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"urls":"stub://a, stub://b","title":"Hi","body":"Hello","type":"success"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, received, 2)
			assert.Equal(t, "Hi", received[0].Title)
			assert.Equal(t, "Hello", received[0].Body)
			assert.Equal(t, notify.TypeSuccess, received[0].Type)

			var resp notify.LogResponseBody
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.Nil(t, resp.Error)
			assert.Len(t, resp.Details, 2)
		})

		t.Run("acceptsArrayURLs", func(t *testing.T) {
			var count int
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error {
						count++
						return nil
					}}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"urls":["stub://a","stub://b"],"body":"Hello","format":"markdown"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, 2, count)
		})

		t.Run("statelessURLsFallback", func(t *testing.T) {
			var gotHost string
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(u *url.URL) (notify.Target, error) {
					gotHost = u.Host
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error { return nil }}, nil
				},
			}

			router := newTestRouter(t, []notify.ServiceOption{notify.WithStatelessURLs([]string{"stub://fallback"})}, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"body":"Hello"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "fallback", gotHost)
		})

		t.Run("appriseHeadersAndQueryParametersWithPrecedence", func(t *testing.T) {
			var got notify.Message
			var gotHost string
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(u *url.URL) (notify.Target, error) {
					gotHost = u.Host
					return stubTarget{sendFn: func(_ context.Context, msg notify.Message) error {
						got = msg
						return nil
					}}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)
			// Payload title wins over header/query; header type & format win over query; query urls & body fill omitted body fields.
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/notify?urls=stub://fromquery&title=QueryTitle&body=QueryBody&type=warning&format=html",
				strings.NewReader(`{"title":"BodyTitle"}`),
			)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Apprise-Title", "HeaderTitle")
			req.Header.Set("X-Apprise-Type", "success")
			req.Header.Set("X-Apprise-Format", "markdown")

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "fromquery", gotHost)
			assert.Equal(t, "BodyTitle", got.Title)
			assert.Equal(t, "QueryBody", got.Body)
			assert.Equal(t, notify.TypeSuccess, got.Type)
			assert.Equal(t, notify.FormatMarkdown, got.Format)
		})

		t.Run("queryOnlyWithoutBody", func(t *testing.T) {
			var got notify.Message
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, msg notify.Message) error {
						got = msg
						return nil
					}}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify?urls=stub://q&title=Hi&body=FromQuery&type=warning&format=text", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "Hi", got.Title)
			assert.Equal(t, "FromQuery", got.Body)
			assert.Equal(t, notify.TypeWarning, got.Type)
			assert.Equal(t, notify.FormatText, got.Format)
		})

		t.Run("logLevelFilteringWithoutCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error { return nil }}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)

			cases := []struct {
				name       string
				level      string
				wantLevels []string
			}{
				{name: "debug", level: "debug", wantLevels: []string{"DEBUG", "INFO"}},
				{name: "trace", level: "trace", wantLevels: []string{"DEBUG", "INFO"}},
				{name: "info", level: "info", wantLevels: []string{"INFO"}},
				{name: "warning", level: "warning", wantLevels: nil},
				{name: "error", level: "error", wantLevels: nil},
				{name: "critical", level: "critical", wantLevels: nil},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"urls":"stub://`+secret+`@host","body":"Hello"}`))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("X-Apprise-Log-Level", tc.level)
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					require.Equal(t, http.StatusOK, rec.Code)
					assert.NotContains(t, rec.Body.String(), secret)

					var resp notify.LogResponseBody
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
					var gotLevels []string
					for _, entry := range resp.Details {
						require.NotEmpty(t, entry)
						gotLevels = append(gotLevels, entry[0])
					}
					assert.Equal(t, tc.wantLevels, gotLevels)
				})
			}
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("deliveryFailureReturns424WithoutCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error {
						return errors.New("upstream 500")
					}}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"urls":"stub://`+secret+`@host","body":"Hello"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusFailedDependency, rec.Code)
			assert.NotContains(t, rec.Body.String(), secret)

			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.NotEmpty(t, body["error"])
		})

		t.Run("invalidPayloadReturns400WithoutCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return nil, errors.New("bad syntax")
				},
			}

			router := newTestRouter(t, nil, plugin)
			cases := map[string]string{
				"notJSON":           "urls=x",
				"missingBody":       `{"urls":"stub://` + secret + `","body":"   "}`,
				"missingURLs":       `{"urls":"","body":"hello"}`,
				"invalidType":       `{"urls":"stub://` + secret + `","body":"hello","type":"critical"}`,
				"invalidFormat":     `{"urls":"stub://` + secret + `","body":"hello","format":"rtf"}`,
				"unsupportedScheme": `{"urls":"unknown://` + secret + `","body":"hello"}`,
				"pluginParseError":  `{"urls":"stub://` + secret + `","body":"hello"}`,
			}

			for name, payload := range cases {
				t.Run(name, func(t *testing.T) {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(payload))
					req.Header.Set("Content-Type", "application/json")
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					assert.Equal(t, http.StatusBadRequest, rec.Code)
					assert.NotContains(t, rec.Body.String(), secret)

					var body map[string]any
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
					assert.NotEmpty(t, body["error"])
				})
			}
		})

		t.Run("detailsEndpointNotFound", func(t *testing.T) {
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/details", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusNotFound, rec.Code)
		})

		t.Run("invalidLogLevelHeaderReturns400", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"urls":"stub://`+secret+`@host","body":"hello"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Apprise-Log-Level", "verbose")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.NotContains(t, rec.Body.String(), secret)
		})

		t.Run("invalidQueryURLNeverLeaksCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return nil, errors.New("bad target")
				},
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify?urls=stub://"+secret+"@host&body=hello", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.NotContains(t, rec.Body.String(), secret)
		})
	})
}
