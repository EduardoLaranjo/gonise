//go:build integration

package main_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testUser1  = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
	testToken1 = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	testUser2  = "aBcDeFgHiJkLmNoPqRsTuVwXyZ1234"
	testToken2 = "9876543210ZyXwVuTsRqPoNmLkJiHg"
)

type recordedFile struct {
	Field       string `json:"field"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size"`
}

type recordedRequest struct {
	Method  string              `json:"method"`
	Host    string              `json:"host"`
	Path    string              `json:"path"`
	Query   url.Values          `json:"query,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	RawBody string              `json:"raw_body"`
	Form    url.Values          `json:"form,omitempty"`
	Files   []recordedFile      `json:"files,omitempty"`
}

type testEnv struct {
	goniseURL  string
	appriseURL string
	mockURL    string
	client     *http.Client
}

func setupEnv(t *testing.T) *testEnv {
	t.Helper()

	env := &testEnv{
		goniseURL:  envOrDefault("GONISE_URL", "http://127.0.0.1:8000"),
		appriseURL: envOrDefault("APPRISE_URL", "http://127.0.0.1:8001"),
		mockURL:    envOrDefault("MOCK_UPSTREAM_URL", "http://127.0.0.1:9000"),
		client:     &http.Client{Timeout: 10 * time.Second},
	}

	env.waitHealthy(t, "mock-upstream", env.mockURL+"/_health")
	env.waitHealthy(t, "gonise", env.goniseURL+"/status")
	env.waitHealthy(t, "apprise", env.appriseURL+"/status")

	env.resetMockResponse(t)
	env.clearRequests(t)
	t.Cleanup(func() {
		env.resetMockResponse(t)
		env.clearRequests(t)
	})

	return env
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return strings.TrimRight(v, "/")
	}
	return fallback
}

func (e *testEnv) waitHealthy(t *testing.T, name, endpoint string) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, nil)
		require.NoError(t, err)

		resp, err := e.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			lastErr = err
		} else {
			lastErr = err
		}

		time.Sleep(250 * time.Millisecond)
	}

	require.Failf(t, "service not healthy", "%s (%s) did not return 200 within timeout: %v", name, endpoint, lastErr)
}

func (e *testEnv) clearRequests(t *testing.T) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, e.mockURL+"/_requests", nil)
	require.NoError(t, err)

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func (e *testEnv) getRequests(t *testing.T) []recordedRequest {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.mockURL+"/_requests", nil)
	require.NoError(t, err)

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var recorded []recordedRequest
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&recorded))
	return recorded
}

func (e *testEnv) setMockResponse(t *testing.T, status int, body string) {
	t.Helper()

	payload, err := json.Marshal(map[string]any{
		"status": status,
		"body":   body,
	})
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.mockURL+"/_response", bytes.NewReader(payload))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func (e *testEnv) resetMockResponse(t *testing.T) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, e.mockURL+"/_response", nil)
	require.NoError(t, err)

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func (e *testEnv) postJSON(t *testing.T, endpoint string, payload any) (int, string) {
	t.Helper()

	var bodyBytes []byte
	switch v := payload.(type) {
	case string:
		bodyBytes = []byte(v)
	default:
		var err error
		bodyBytes, err = json.Marshal(v)
		require.NoError(t, err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, string(respBody)
}

func (e *testEnv) sendAndCapture(t *testing.T, endpoint string, payload any) (int, string, []recordedRequest) {
	t.Helper()

	e.clearRequests(t)
	status, body := e.postJSON(t, endpoint, payload)
	return status, body, e.getRequests(t)
}

func (e *testEnv) sendFormAndCapture(t *testing.T, endpoint string, form url.Values) (int, string, []recordedRequest) {
	t.Helper()

	e.clearRequests(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, string(respBody), e.getRequests(t)
}

func (e *testEnv) sendWithHeadersAndCapture(t *testing.T, endpoint string, payload any, headers map[string]string) (int, string, []recordedRequest) {
	t.Helper()

	e.clearRequests(t)

	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = json.Marshal(payload)
		require.NoError(t, err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	require.NoError(t, err)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, string(respBody), e.getRequests(t)
}

func (e *testEnv) sendMultipartAndCapture(t *testing.T, endpoint string, fields map[string]string, filename, contentType string, data []byte) (int, string, []recordedRequest) {
	t.Helper()

	e.clearRequests(t)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		require.NoError(t, mw.WriteField(k, v))
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="attach"; filename="`+filename+`"`)
	h.Set("Content-Type", contentType)
	part, err := mw.CreatePart(h)
	require.NoError(t, err)
	_, err = part.Write(data)
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, &buf)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, string(respBody), e.getRequests(t)
}

func assertNoSecrets(t *testing.T, text string) {
	t.Helper()

	for _, secret := range []string{testUser1, testToken1, testUser2, testToken2} {
		assert.NotContains(t, text, secret, "response leaked credential")
	}
}

func collectDevicesByCredential(reqs []recordedRequest) map[string][]string {
	out := make(map[string][]string)
	for _, r := range reqs {
		key := r.Form.Get("user") + "@" + r.Form.Get("token")
		dev := strings.TrimSpace(r.Form.Get("device"))
		if dev == "" {
			if _, ok := out[key]; !ok {
				out[key] = nil
			}
			continue
		}
		for _, part := range strings.Split(dev, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out[key] = append(out[key], trimmed)
			}
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

func firstByCredential(reqs []recordedRequest) map[string]recordedRequest {
	out := make(map[string]recordedRequest)
	for _, r := range reqs {
		key := r.Form.Get("user") + "@" + r.Form.Get("token")
		if _, exists := out[key]; !exists {
			out[key] = r
		}
	}
	return out
}

func normalizePriority(v string) string {
	if v == "" {
		return "0"
	}
	return v
}

func TestEndpoints(t *testing.T) {
	env := setupEnv(t)

	t.Run("happyPath", func(t *testing.T) {
		t.Run("statusReturns200", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, env.goniseURL+"/status", nil)
			require.NoError(t, err)

			resp, err := env.client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})

		t.Run("docsReturns200", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, env.goniseURL+"/docs", nil)
			require.NoError(t, err)

			resp, err := env.client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})

		t.Run("openAPISpecReturns200", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, env.goniseURL+"/openapi.json", nil)
			require.NoError(t, err)

			resp, err := env.client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("detailsReturns404", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, env.goniseURL+"/details", nil)
			require.NoError(t, err)

			resp, err := env.client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusNotFound, resp.StatusCode)
		})
	})
}

func TestAppriseDifferentialNotify(t *testing.T) {
	env := setupEnv(t)

	url1 := "pover://" + testUser1 + "@" + testToken1
	url2 := "pover://" + testUser2 + "@" + testToken2

	t.Run("happyPath", func(t *testing.T) {
		t.Run("docoCDPayload", func(t *testing.T) {
			payload := map[string]string{
				"urls":  url1,
				"title": "✅ Deployment completed",
				"body":  "stack: grafana",
				"type":  "success",
			}

			goniseStatus, _, goniseReqs := env.sendAndCapture(t, env.goniseURL+"/notify", payload)
			appriseStatus, _, appriseReqs := env.sendAndCapture(t, env.appriseURL+"/notify", payload)

			assert.Equal(t, http.StatusOK, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)

			require.Len(t, goniseReqs, 1)
			require.Len(t, appriseReqs, 1)

			pForm := goniseReqs[0].Form
			aForm := appriseReqs[0].Form

			assert.Equal(t, "/1/messages.json", goniseReqs[0].Path)
			assert.Equal(t, appriseReqs[0].Path, goniseReqs[0].Path)
			assert.Equal(t, aForm.Get("token"), pForm.Get("token"))
			assert.Equal(t, aForm.Get("user"), pForm.Get("user"))
			assert.Equal(t, aForm.Get("title"), pForm.Get("title"))
			assert.Equal(t, aForm.Get("message"), pForm.Get("message"))
			assert.Equal(t, aForm.Get("device"), pForm.Get("device"))
			assert.Equal(t, normalizePriority(aForm.Get("priority")), normalizePriority(pForm.Get("priority")))
			assert.Equal(t, aForm.Get("url"), pForm.Get("url"))
			assert.Equal(t, aForm.Get("url_title"), pForm.Get("url_title"))
		})

		t.Run("multipleURLsAndPushoverOptions", func(t *testing.T) {
			urls := url1 + "/phone/laptop?priority=high&sound=siren&url=https://example.com&url_title=Open, " + url2
			payload := map[string]string{
				"urls":  urls,
				"title": "Alert",
				"body":  "disk usage high",
				"type":  "warning",
			}

			goniseStatus, _, goniseReqs := env.sendAndCapture(t, env.goniseURL+"/notify", payload)
			appriseStatus, _, appriseReqs := env.sendAndCapture(t, env.appriseURL+"/notify", payload)

			assert.Equal(t, http.StatusOK, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)

			assert.Equal(t, collectDevicesByCredential(appriseReqs), collectDevicesByCredential(goniseReqs))

			pByCred := firstByCredential(goniseReqs)
			aByCred := firstByCredential(appriseReqs)
			require.Len(t, pByCred, 2)
			require.Len(t, aByCred, 2)

			key1 := testUser1 + "@" + testToken1
			pForm1 := pByCred[key1].Form
			aForm1 := aByCred[key1].Form

			assert.Equal(t, aForm1.Get("token"), pForm1.Get("token"))
			assert.Equal(t, aForm1.Get("user"), pForm1.Get("user"))
			assert.Equal(t, aForm1.Get("title"), pForm1.Get("title"))
			assert.Equal(t, aForm1.Get("message"), pForm1.Get("message"))
			assert.Equal(t, aForm1.Get("priority"), pForm1.Get("priority"))
			assert.Equal(t, "1", pForm1.Get("priority"))
			assert.Equal(t, aForm1.Get("sound"), pForm1.Get("sound"))
			assert.Equal(t, "siren", pForm1.Get("sound"))
			assert.Equal(t, aForm1.Get("url"), pForm1.Get("url"))
			assert.Equal(t, "https://example.com", pForm1.Get("url"))
			assert.Equal(t, aForm1.Get("url_title"), pForm1.Get("url_title"))
			assert.Equal(t, "Open", pForm1.Get("url_title"))

			key2 := testUser2 + "@" + testToken2
			pForm2 := pByCred[key2].Form
			aForm2 := aByCred[key2].Form

			assert.Equal(t, aForm2.Get("token"), pForm2.Get("token"))
			assert.Equal(t, aForm2.Get("user"), pForm2.Get("user"))
			assert.Equal(t, aForm2.Get("title"), pForm2.Get("title"))
			assert.Equal(t, aForm2.Get("message"), pForm2.Get("message"))
		})

		t.Run("arrayURLsFormat", func(t *testing.T) {
			payload := map[string]any{
				"urls":  []string{url1, url2},
				"title": "Array Delivery",
				"body":  "sent to two targets",
				"type":  "info",
			}

			goniseStatus, _, goniseReqs := env.sendAndCapture(t, env.goniseURL+"/notify", payload)
			appriseStatus, _, appriseReqs := env.sendAndCapture(t, env.appriseURL+"/notify", payload)

			assert.Equal(t, http.StatusOK, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)
			require.Len(t, goniseReqs, 2)
			require.Len(t, appriseReqs, 2)

			pByCred := firstByCredential(goniseReqs)
			aByCred := firstByCredential(appriseReqs)
			for _, key := range []string{testUser1 + "@" + testToken1, testUser2 + "@" + testToken2} {
				require.Contains(t, pByCred, key)
				require.Contains(t, aByCred, key)
				assert.Equal(t, aByCred[key].Form.Get("title"), pByCred[key].Form.Get("title"))
				assert.Equal(t, aByCred[key].Form.Get("message"), pByCred[key].Form.Get("message"))
			}
		})

		t.Run("formURLEncodedPayload", func(t *testing.T) {
			form := url.Values{
				"urls":  {url1},
				"title": {"Form Notification"},
				"body":  {"delivered via form-urlencoded"},
				"type":  {"info"},
			}

			goniseStatus, _, goniseReqs := env.sendFormAndCapture(t, env.goniseURL+"/notify", form)
			appriseStatus, _, appriseReqs := env.sendFormAndCapture(t, env.appriseURL+"/notify", form)

			assert.Equal(t, http.StatusOK, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)
			require.Len(t, goniseReqs, 1)
			require.Len(t, appriseReqs, 1)

			assert.Equal(t, appriseReqs[0].Form.Get("token"), goniseReqs[0].Form.Get("token"))
			assert.Equal(t, appriseReqs[0].Form.Get("user"), goniseReqs[0].Form.Get("user"))
			assert.Equal(t, appriseReqs[0].Form.Get("title"), goniseReqs[0].Form.Get("title"))
			assert.Equal(t, appriseReqs[0].Form.Get("message"), goniseReqs[0].Form.Get("message"))
		})

		t.Run("appriseHeadersAndQueryParameters", func(t *testing.T) {
			payload := map[string]string{
				"urls": url1,
				"body": "header and query delivery",
			}
			headers := map[string]string{
				"X-Apprise-Title":     "Header Title",
				"X-Apprise-Type":      "success",
				"X-Apprise-Log-Level": "debug",
			}

			goniseStatus, goniseBody, goniseReqs := env.sendWithHeadersAndCapture(t, env.goniseURL+"/notify?title=QueryTitle", payload, headers)
			appriseStatus, _, appriseReqs := env.sendWithHeadersAndCapture(t, env.appriseURL+"/notify?title=QueryTitle", payload, headers)

			assert.Equal(t, http.StatusOK, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)
			assertNoSecrets(t, goniseBody)
			require.Len(t, goniseReqs, 1)
			require.Len(t, appriseReqs, 1)

			assert.Equal(t, appriseReqs[0].Form.Get("token"), goniseReqs[0].Form.Get("token"))
			assert.Equal(t, appriseReqs[0].Form.Get("user"), goniseReqs[0].Form.Get("user"))
			assert.Equal(t, appriseReqs[0].Form.Get("title"), goniseReqs[0].Form.Get("title"))
			assert.Equal(t, "Header Title", goniseReqs[0].Form.Get("title"))
			assert.Equal(t, appriseReqs[0].Form.Get("message"), goniseReqs[0].Form.Get("message"))
		})

		t.Run("multipartAttachmentUpload", func(t *testing.T) {
			// Minimal valid 1x1 transparent PNG.
			pngBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")
			require.NoError(t, err)

			fields := map[string]string{
				"urls":  url1,
				"title": "Camera Snapshot",
				"body":  "Motion detected",
				"type":  "info",
			}

			goniseStatus, _, goniseReqs := env.sendMultipartAndCapture(t, env.goniseURL+"/notify", fields, "pixel.png", "image/png", pngBytes)
			appriseStatus, _, appriseReqs := env.sendMultipartAndCapture(t, env.appriseURL+"/notify", fields, "pixel.png", "image/png", pngBytes)

			assert.Equal(t, http.StatusOK, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)
			require.Len(t, goniseReqs, 1)
			require.Len(t, appriseReqs, 1)

			assert.Equal(t, appriseReqs[0].Form.Get("token"), goniseReqs[0].Form.Get("token"))
			assert.Equal(t, appriseReqs[0].Form.Get("user"), goniseReqs[0].Form.Get("user"))
			assert.Equal(t, appriseReqs[0].Form.Get("title"), goniseReqs[0].Form.Get("title"))
			assert.Equal(t, appriseReqs[0].Form.Get("message"), goniseReqs[0].Form.Get("message"))
			require.Len(t, goniseReqs[0].Files, 1)
			require.Len(t, appriseReqs[0].Files, 1)
			assert.Equal(t, "attachment", goniseReqs[0].Files[0].Field)
			assert.Equal(t, appriseReqs[0].Files[0].Field, goniseReqs[0].Files[0].Field)
			assert.Equal(t, int64(len(pngBytes)), goniseReqs[0].Files[0].Size)
			assert.Equal(t, appriseReqs[0].Files[0].Size, goniseReqs[0].Files[0].Size)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("upstreamFailureReturns424WithoutCredentials", func(t *testing.T) {
			env.setMockResponse(t, http.StatusBadRequest, `{"status":0,"errors":["application token is invalid"]}`)
			t.Cleanup(func() { env.resetMockResponse(t) })

			payload := map[string]string{
				"urls":  url1,
				"title": "Failing Delivery",
				"body":  "should fail",
				"type":  "failure",
			}

			goniseStatus, goniseBody, _ := env.sendAndCapture(t, env.goniseURL+"/notify", payload)
			appriseStatus, _, _ := env.sendAndCapture(t, env.appriseURL+"/notify", payload)

			assert.Equal(t, http.StatusFailedDependency, goniseStatus)
			assert.Equal(t, appriseStatus, goniseStatus)
			assertNoSecrets(t, goniseBody)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal([]byte(goniseBody), &parsed))
			assert.NotEmpty(t, parsed["error"])
		})

		t.Run("invalidRequestsReturn400WithoutCredentials", func(t *testing.T) {
			cases := []struct {
				name            string
				payload         map[string]any
				compareApprise4 bool
			}{
				{
					name:            "missingBody",
					payload:         map[string]any{"urls": url1, "title": "t", "body": "   "},
					compareApprise4: true,
				},
				{
					name:            "missingURLs",
					payload:         map[string]any{"urls": "", "title": "t", "body": "hello"},
					compareApprise4: true,
				},
				{
					name:            "invalidType",
					payload:         map[string]any{"urls": url1, "title": "t", "body": "hello", "type": "critical"},
					compareApprise4: true,
				},
				{
					name:            "invalidScheme",
					payload:         map[string]any{"urls": "unknownscheme://" + testUser1 + "@" + testToken1, "body": "hello"},
					compareApprise4: false,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					goniseStatus, goniseBody, goniseReqs := env.sendAndCapture(t, env.goniseURL+"/notify", tc.payload)
					assert.Equal(t, http.StatusBadRequest, goniseStatus)
					assert.Empty(t, goniseReqs)
					assertNoSecrets(t, goniseBody)

					var parsed map[string]any
					require.NoError(t, json.Unmarshal([]byte(goniseBody), &parsed))
					assert.NotEmpty(t, parsed["error"])

					appriseStatus, _, appriseReqs := env.sendAndCapture(t, env.appriseURL+"/notify", tc.payload)
					assert.Empty(t, appriseReqs)
					if tc.compareApprise4 {
						assert.Equal(t, http.StatusBadRequest, appriseStatus)
					} else {
						assert.NotEqual(t, http.StatusOK, appriseStatus)
					}
				})
			}
		})
	})
}
