package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
			var mu sync.Mutex
			var received []notify.Message
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, msg notify.Message) error {
						mu.Lock()
						received = append(received, msg)
						mu.Unlock()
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
			var count atomic.Int32
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error {
						count.Add(1)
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
			assert.Equal(t, int32(2), count.Load())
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
			var mu sync.Mutex
			var received []notify.Message
			var hosts []string
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(u *url.URL) (notify.Target, error) {
					hosts = append(hosts, u.Host)
					return stubTarget{sendFn: func(_ context.Context, msg notify.Message) error {
						mu.Lock()
						received = append(received, msg)
						mu.Unlock()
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

		t.Run("acceptsRawTextContentTypesWithHeaders", func(t *testing.T) {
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

					router := newTestRouter(t, nil, plugin)
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify?urls=stub://default", strings.NewReader(tc.body))
					req.Header.Set("Content-Type", tc.contentType)
					req.Header.Set("X-Apprise-Title", "Raw Title")
					req.Header.Set("X-Apprise-Type", "warning")
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					require.Equal(t, http.StatusOK, rec.Code)
					assert.Equal(t, "Raw Title", got.Title)
					assert.Equal(t, tc.body, got.Body)
					assert.Equal(t, tc.wantFormat, got.Format)
					assert.Equal(t, notify.TypeWarning, got.Type)
				})
			}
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

		t.Run("acceptsMultipartWithAttachments", func(t *testing.T) {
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

			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			require.NoError(t, mw.WriteField("urls", "stub://a"))
			require.NoError(t, mw.WriteField("title", "Snapshot"))
			require.NoError(t, mw.WriteField("body", "Motion detected"))
			require.NoError(t, mw.WriteField("type", "warning"))

			h1 := make(textproto.MIMEHeader)
			h1.Set("Content-Disposition", `form-data; name="attach"; filename="../../camera/snap.png"`)
			h1.Set("Content-Type", "image/png")
			p1, err := mw.CreatePart(h1)
			require.NoError(t, err)
			_, err = p1.Write([]byte("\x89PNG\r\n\x1a\nfake-png-bytes"))
			require.NoError(t, err)

			p2, err := mw.CreateFormFile("attachment", "log.txt")
			require.NoError(t, err)
			_, err = io.WriteString(p2, "plain text log")
			require.NoError(t, err)

			require.NoError(t, mw.Close())

			router := newTestRouter(t, nil, plugin)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", &buf)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "Snapshot", got.Title)
			assert.Equal(t, "Motion detected", got.Body)
			assert.Equal(t, notify.TypeWarning, got.Type)
			require.Len(t, got.Attachments, 2)

			assert.Equal(t, "snap.png", got.Attachments[0].Filename)
			assert.Equal(t, "image/png", got.Attachments[0].ContentType)
			assert.Equal(t, []byte("\x89PNG\r\n\x1a\nfake-png-bytes"), got.Attachments[0].Data)

			assert.Equal(t, "log.txt", got.Attachments[1].Filename)
			assert.Contains(t, got.Attachments[1].ContentType, "text/plain")
			assert.Equal(t, []byte("plain text log"), got.Attachments[1].Data)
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
				"multipart/form-data",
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
				"malformedJSON":     `{"urls":"stub://` + secret,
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

		t.Run("multipartErrorsReturn400WithoutCredentials", func(t *testing.T) {
			const secret = "super-secret-token-value"
			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error { return nil }}, nil
				},
			}
			router := newTestRouter(t, nil, plugin)

			t.Run("missingBoundary", func(t *testing.T) {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader("stub://"+secret))
				req.Header.Set("Content-Type", "multipart/form-data")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				assert.Equal(t, http.StatusBadRequest, rec.Code)
				assert.NotContains(t, rec.Body.String(), secret)
			})

			t.Run("emptyAttachment", func(t *testing.T) {
				var buf bytes.Buffer
				mw := multipart.NewWriter(&buf)
				require.NoError(t, mw.WriteField("urls", "stub://"+secret+"@host"))
				require.NoError(t, mw.WriteField("body", "hello"))
				_, err := mw.CreateFormFile("attach", "empty.png")
				require.NoError(t, err)
				require.NoError(t, mw.Close())

				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", &buf)
				req.Header.Set("Content-Type", mw.FormDataContentType())
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				assert.Equal(t, http.StatusBadRequest, rec.Code)
				assert.NotContains(t, rec.Body.String(), secret)
			})

			t.Run("tooManyAttachments", func(t *testing.T) {
				var buf bytes.Buffer
				mw := multipart.NewWriter(&buf)
				require.NoError(t, mw.WriteField("urls", "stub://"+secret+"@host"))
				require.NoError(t, mw.WriteField("body", "hello"))
				for range notify.MaxAttachments + 1 {
					p, err := mw.CreateFormFile("attach", "file.txt")
					require.NoError(t, err)
					_, err = io.WriteString(p, "x")
					require.NoError(t, err)
				}
				require.NoError(t, mw.Close())

				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", &buf)
				req.Header.Set("Content-Type", mw.FormDataContentType())
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				assert.Equal(t, http.StatusBadRequest, rec.Code)
				assert.NotContains(t, rec.Body.String(), secret)
			})
		})
	})
}

func TestServiceConcurrentFanout(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("boundedParallelismWithDeterministicOrdering", func(t *testing.T) {
			const (
				totalTargets = 9
				maxWorkers   = 3
			)

			var active atomic.Int32
			var peak atomic.Int32

			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(u *url.URL) (notify.Target, error) {
					idx, err := strconv.Atoi(u.Host)
					if err != nil {
						return nil, err
					}
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error {
						cur := active.Add(1)
						for {
							prev := peak.Load()
							if cur <= prev || peak.CompareAndSwap(prev, cur) {
								break
							}
						}
						time.Sleep(time.Duration(totalTargets-idx) * 5 * time.Millisecond)
						active.Add(-1)
						return nil
					}}, nil
				},
			}

			reg, err := notify.NewRegistry(plugin)
			require.NoError(t, err)

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			svc := notify.NewService(reg, logger, notify.WithConcurrency(maxWorkers))

			urls := make([]string, 0, totalTargets)
			for i := range totalTargets {
				urls = append(urls, "stub://"+strconv.Itoa(i))
			}

			res, err := svc.Notify(t.Context(), notify.NotifyInput{
				URLs: urls,
				Body: "fanout test",
			})
			require.NoError(t, err)
			assert.Equal(t, totalTargets, res.Delivered)
			assert.Equal(t, 0, res.Failed)
			assert.Len(t, res.Details, totalTargets)
			assert.Greater(t, peak.Load(), int32(1), "expected concurrent delivery")
			assert.LessOrEqual(t, peak.Load(), int32(maxWorkers), "exceeded concurrency bound")
		})

		t.Run("sequentialWhenConcurrencyOne", func(t *testing.T) {
			var active atomic.Int32
			var peak atomic.Int32

			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(_ *url.URL) (notify.Target, error) {
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error {
						cur := active.Add(1)
						for {
							prev := peak.Load()
							if cur <= prev || peak.CompareAndSwap(prev, cur) {
								break
							}
						}
						time.Sleep(5 * time.Millisecond)
						active.Add(-1)
						return nil
					}}, nil
				},
			}

			reg, err := notify.NewRegistry(plugin)
			require.NoError(t, err)

			svc := notify.NewService(reg, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.WithConcurrency(1))
			res, err := svc.Notify(t.Context(), notify.NotifyInput{
				URLs: []string{"stub://a", "stub://b", "stub://c"},
				Body: "sequential test",
			})
			require.NoError(t, err)
			assert.Equal(t, 3, res.Delivered)
			assert.Equal(t, int32(1), peak.Load())
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("partialFailurePreservesDeterministicOrder", func(t *testing.T) {
			const secret = "super-secret-token-value"

			plugin := &stubPlugin{
				name:    "Stub",
				schemes: []string{"stub"},
				parseFn: func(u *url.URL) (notify.Target, error) {
					host := u.Host
					return stubTarget{sendFn: func(_ context.Context, _ notify.Message) error {
						if host == "fail1" {
							time.Sleep(15 * time.Millisecond)
							return errors.New("upstream error")
						}
						if host == "fail3" {
							time.Sleep(2 * time.Millisecond)
							return errors.New("upstream error")
						}
						time.Sleep(8 * time.Millisecond)
						return nil
					}}, nil
				},
			}

			reg, err := notify.NewRegistry(plugin)
			require.NoError(t, err)

			svc := notify.NewService(reg, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.WithConcurrency(4))
			res, err := svc.Notify(t.Context(), notify.NotifyInput{
				URLs: []string{
					"stub://" + secret + "@ok0",
					"stub://" + secret + "@fail1",
					"stub://" + secret + "@ok2",
					"stub://" + secret + "@fail3",
				},
				Body: "partial failure",
			})
			require.ErrorIs(t, err, notify.ErrDeliveryFailed)
			assert.Equal(t, 2, res.Delivered)
			assert.Equal(t, 2, res.Failed)
			require.Len(t, res.Details, 4)

			assert.Equal(t, "INFO", res.Details[0][0])
			assert.Equal(t, "Sent to Stub", res.Details[0][2])
			assert.Equal(t, "ERROR", res.Details[1][0])
			assert.Equal(t, "Failed to send to Stub (url 1)", res.Details[1][2])
			assert.Equal(t, "INFO", res.Details[2][0])
			assert.Equal(t, "Sent to Stub", res.Details[2][2])
			assert.Equal(t, "ERROR", res.Details[3][0])
			assert.Equal(t, "Failed to send to Stub (url 3)", res.Details[3][2])

			for _, entry := range res.Details {
				for _, field := range entry {
					assert.NotContains(t, field, secret)
				}
			}
		})
	})
}
