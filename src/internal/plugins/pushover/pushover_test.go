package pushover_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpclient"
	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpserver"
	"github.com/EduardoLaranjo/gonise/src/internal/notify"
	"github.com/EduardoLaranjo/gonise/src/internal/plugins/plugintest"
	"github.com/EduardoLaranjo/gonise/src/internal/plugins/pushover"
)

const (
	testUser  = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
	testToken = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
)

var testURL = "pover://" + testUser + "@" + testToken

func fakePushover(t *testing.T, status int, reply string) (*httptest.Server, *[]url.Values) {
	t.Helper()

	var got []url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		require.NoError(t, r.ParseForm())
		got = append(got, r.PostForm)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)

	return srv, &got
}

func newTestRouter(t *testing.T, opts ...pushover.Option) http.Handler {
	t.Helper()

	reg, err := notify.NewRegistry(pushover.New(opts...))
	require.NoError(t, err)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := notify.NewService(reg, logger)

	router := chi.NewMux()
	api := httpserver.NewAPI(router, "gonise-test", "test")
	httpserver.RegisterStatus(api, httpserver.StatusOptions{StatelessEnabled: true})
	notify.RegisterHandlers(api, svc, logger)

	return router
}

func postNotify(t *testing.T, handler http.Handler, payload string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notify", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	return rec
}

func docoBody(t *testing.T, urls, title, body, typ string) string {
	t.Helper()

	b, err := json.Marshal(map[string]string{
		"urls":  urls,
		"title": title,
		"body":  body,
		"type":  typ,
	})
	require.NoError(t, err)

	return string(b)
}

func TestPushoverConformance(t *testing.T) {
	plugintest.RunConformance(t, plugintest.Config{
		NewPlugin: func(endpoint string) notify.Plugin {
			return pushover.New(pushover.WithEndpoint(endpoint))
		},
		ValidURL: testURL,
		Secrets:  []string{testUser, testToken},
		InvalidURLs: map[string]string{
			"missingUser":     "pover://" + testToken,
			"passwordPresent": "pover://" + testUser + ":secret@" + testToken,
			"shortUserKey":    "pover://short@" + testToken,
			"shortAppToken":   "pover://" + testUser + "@short",
			"invalidPriority": testURL + "?priority=emergency",
		},
	})
}

func TestPushoverNotify(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		// Sends the exact body Doco-CD v0.134.0 sends.
		t.Run("docoCDRequest", func(t *testing.T) {
			srv, got := fakePushover(t, http.StatusOK, `{"status":1}`)
			router := newTestRouter(t, pushover.WithEndpoint(srv.URL), pushover.WithHTTPClient(srv.Client()))

			rec := postNotify(t, router, docoBody(t, testURL, "✅ Deployment completed", "stack: grafana", "success"))

			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, *got, 1)

			form := (*got)[0]
			assert.Equal(t, testToken, form.Get("token"))
			assert.Equal(t, testUser, form.Get("user"))
			assert.Equal(t, "✅ Deployment completed", form.Get("title"))
			assert.Equal(t, "stack: grafana", form.Get("message"))

			for _, key := range []string{"device", "priority", "sound", "url", "url_title"} {
				assert.False(t, form.Has(key), "unexpected key %s", key)
			}
		})

		t.Run("retriesTransient503AndSucceeds", func(t *testing.T) {
			var attempts atomic.Int32
			var gotForm url.Values

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.NoError(t, r.ParseForm())
				gotForm = r.PostForm
				if attempts.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"status":0,"errors":["temporary outage"]}`)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"status":1}`)
			}))
			t.Cleanup(srv.Close)

			client := httpclient.New(
				httpclient.WithBaseTransport(srv.Client().Transport),
				httpclient.WithMaxRetries(2),
				httpclient.WithBackoff(time.Millisecond, 5*time.Millisecond),
			)
			router := newTestRouter(t, pushover.WithEndpoint(srv.URL), pushover.WithHTTPClient(client))

			rec := postNotify(t, router, docoBody(t, testURL, "Retry", "recovered", "info"))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, int32(2), attempts.Load())
			assert.Equal(t, testToken, gotForm.Get("token"))
			assert.Equal(t, "recovered", gotForm.Get("message"))
		})

		t.Run("optionsAndSeveralURLs", func(t *testing.T) {
			srv, got := fakePushover(t, http.StatusOK, `{"status":1}`)
			router := newTestRouter(t, pushover.WithEndpoint(srv.URL))

			longTitle := strings.Repeat("á", 300)
			longBody := strings.Repeat("é", 2000)
			urls := testURL + "/phone/laptop?priority=high&sound=siren&url=https://example.com&url_title=Open, " + testURL
			rec := postNotify(t, router, docoBody(t, urls, longTitle, longBody, ""))

			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, *got, 2)

			form := (*got)[0]
			assert.Equal(t, "phone,laptop", form.Get("device"))
			assert.Equal(t, "1", form.Get("priority"))
			assert.Equal(t, "siren", form.Get("sound"))
			assert.Equal(t, "https://example.com", form.Get("url"))
			assert.Equal(t, "Open", form.Get("url_title"))
			assert.Equal(t, 250, utf8.RuneCountInString(form.Get("title")))
			assert.True(t, strings.HasSuffix(form.Get("title"), "…"))
			assert.Equal(t, 1024, utf8.RuneCountInString(form.Get("message")))
			assert.True(t, strings.HasSuffix(form.Get("message"), "…"))

			second := (*got)[1]
			assert.False(t, second.Has("device"))
			assert.False(t, second.Has("priority"))
		})

		t.Run("priorityValues", func(t *testing.T) {
			cases := []struct {
				name  string
				param string
				want  string
			}{
				{name: "low", param: "low", want: "-2"},
				{name: "moderate", param: "moderate", want: "-1"},
				{name: "normal", param: "normal", want: ""},
				{name: "high", param: "high", want: "1"},
				{name: "numericLow", param: "-2", want: "-2"},
				{name: "numericModerate", param: "-1", want: "-1"},
				{name: "numericNormal", param: "0", want: ""},
				{name: "numericHigh", param: "1", want: "1"},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					srv, got := fakePushover(t, http.StatusOK, `{"status":1}`)
					router := newTestRouter(t, pushover.WithEndpoint(srv.URL))

					rec := postNotify(t, router, docoBody(t, testURL+"?priority="+tc.param, "", "hello", ""))
					require.Equal(t, http.StatusOK, rec.Code)
					require.Len(t, *got, 1)

					form := (*got)[0]
					if tc.want == "" {
						assert.False(t, form.Has("priority"))
					} else {
						assert.Equal(t, tc.want, form.Get("priority"))
					}
				})
			}
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("upstreamFailureReturns424WithoutCredentials", func(t *testing.T) {
			srv, _ := fakePushover(t, http.StatusBadRequest, `{"status":0,"errors":["application token is invalid"]}`)
			router := newTestRouter(t, pushover.WithEndpoint(srv.URL))

			rec := postNotify(t, router, docoBody(t, testURL, "t", "b", "failure"))

			require.Equal(t, http.StatusFailedDependency, rec.Code)
			assert.NotContains(t, rec.Body.String(), testToken)
			assert.NotContains(t, rec.Body.String(), testUser)

			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.NotEmpty(t, body["error"])
		})

		t.Run("badRequestsReturn400WithoutCredentials", func(t *testing.T) {
			srv, got := fakePushover(t, http.StatusOK, `{"status":1}`)
			router := newTestRouter(t, pushover.WithEndpoint(srv.URL))

			cases := map[string]string{
				"notJSON":           "urls=x",
				"noBody":            docoBody(t, testURL, "t", " ", ""),
				"noURLs":            docoBody(t, "", "t", "b", ""),
				"badType":           docoBody(t, testURL, "t", "b", "error"),
				"unsupportedScheme": docoBody(t, "tgram://bot/chat", "t", "b", ""),
				"shortUserKey":      docoBody(t, "pover://short@"+testToken, "t", "b", ""),
				"unknownParameter":  docoBody(t, testURL+"?retry=60", "t", "b", ""),
				"emergencyPriority": docoBody(t, testURL+"?priority=emergency", "t", "b", ""),
			}

			for name, payload := range cases {
				t.Run(name, func(t *testing.T) {
					rec := postNotify(t, router, payload)
					assert.Equal(t, http.StatusBadRequest, rec.Code)
					assert.NotContains(t, rec.Body.String(), testToken)
					assert.NotContains(t, rec.Body.String(), testUser)
				})
			}

			assert.Empty(t, *got)
		})
	})
}
