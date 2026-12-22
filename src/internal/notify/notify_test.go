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

		t.Run("acceptsFormURLEncoded", func(t *testing.T) {
			var received []notify.Message
			var hosts []string
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(u *url.URL) (notify.Target, error) {
					hosts = append(hosts, u.Host)
					return stubTarget{sendFn: func(_ context.Context, msg notify.Message) error {
						received = append(received, msg)
						return nil
					}}, nil
				},
			}

			router := newTestRouter(t, nil, plugin)
			form := url.Values{
				"urls":   {"stub://first", "stub://second"},
				"title":  {"Deploy"},
				"body":   {"stack: web"},
				"type":   {"success"},
				"format": {"markdown"},
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, []string{"first", "second"}, hosts)
			require.Len(t, received, 2)
			assert.Equal(t, "Deploy", received[0].Title)
			assert.Equal(t, "stack: web", received[0].Body)
			assert.Equal(t, notify.TypeSuccess, received[0].Type)
			assert.Equal(t, notify.FormatMarkdown, received[0].Format)
		})

		t.Run("acceptsRawTextContentTypes", func(t *testing.T) {
			cases := []struct {
				name        string
				contentType string
				body        string
				wantFormat  string
			}{
				{
					name:        "textPlain",
					contentType: "text/plain; charset=utf-8",
					body:        "plain message",
					wantFormat:  notify.FormatText,
				},
				{
					name:        "textMarkdown",
					contentType: "text/markdown",
					body:        "**bold** message",
					wantFormat:  notify.FormatMarkdown,
				},
				{
					name:        "textHTML",
					contentType: "text/html; charset=utf-8",
					body:        "<b>bold</b> message",
					wantFormat:  notify.FormatHTML,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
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

					router := newTestRouter(t, []notify.ServiceOption{notify.WithStatelessURLs([]string{"stub://default"})}, plugin)
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(tc.body))
					req.Header.Set("Content-Type", tc.contentType)
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					require.Equal(t, http.StatusOK, rec.Code)
					assert.Equal(t, tc.body, got.Body)
					assert.Equal(t, tc.wantFormat, got.Format)
					assert.Equal(t, notify.TypeInfo, got.Type)
				})
			}
		})

		t.Run("openAPIDocumentsSupportedContentTypes", func(t *testing.T) {
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/openapi.json", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)

			var spec struct {
				Paths map[string]struct {
					Post struct {
						RequestBody struct {
							Content map[string]any `json:"content"`
						} `json:"requestBody"`
					} `json:"post"`
				} `json:"paths"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &spec))

			content := spec.Paths["/notify"].Post.RequestBody.Content
			for _, ct := range []string{
				"application/json",
				"application/x-www-form-urlencoded",
				"text/plain",
				"text/markdown",
				"text/html",
			} {
				assert.Contains(t, content, ct)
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

		t.Run("unsupportedContentTypeReturns415WithoutCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader("stub://"+secret))
			req.Header.Set("Content-Type", "application/xml")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusUnsupportedMediaType, rec.Code)
			assert.NotContains(t, rec.Body.String(), secret)
		})

		t.Run("invalidContentTypeHeaderReturns400", func(t *testing.T) {
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"body":"hello"}`))
			req.Header.Set("Content-Type", "invalid/type; broken=")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
		})

		t.Run("malformedFormBodyReturns400WithoutCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader("urls=stub://"+secret+"%ZZ&body=hello"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.NotContains(t, rec.Body.String(), secret)
		})

		t.Run("malformedJSONNeverLeaksCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) { return nil, nil },
			}

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(`{"urls":"stub://`+secret))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.NotContains(t, rec.Body.String(), secret)
		})
	})
}
