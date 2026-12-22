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

		t.Run("openAPIDocumentsMultipartFormData", func(t *testing.T) {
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
			assert.Contains(t, content, "application/json")
			assert.Contains(t, content, "multipart/form-data")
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
