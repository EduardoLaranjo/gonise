package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateEphemeralCerts(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("generatesValidCAAndLeafForHosts", func(t *testing.T) {
			certs, err := generateEphemeralCerts([]string{"api.pushover.net", "127.0.0.1"})
			require.NoError(t, err)
			require.NotEmpty(t, certs.caPEM)
			require.NotEmpty(t, certs.tlsCert.Certificate)

			pool := x509.NewCertPool()
			require.True(t, pool.AppendCertsFromPEM(certs.caPEM))

			leaf, err := x509.ParseCertificate(certs.tlsCert.Certificate[0])
			require.NoError(t, err)

			_, err = leaf.Verify(x509.VerifyOptions{
				Roots:   pool,
				DNSName: "api.pushover.net",
			})
			require.NoError(t, err)

			_, err = leaf.Verify(x509.VerifyOptions{
				Roots:   pool,
				DNSName: "127.0.0.1",
			})
			require.NoError(t, err)

			outPath := filepath.Join(t.TempDir(), "certs", "ca.crt")
			require.NoError(t, writeFileAtomic(outPath, certs.caPEM))

			written, err := os.ReadFile(outPath)
			require.NoError(t, err)
			assert.Equal(t, certs.caPEM, written)
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("emptyHosts", func(t *testing.T) {
			_, err := generateEphemeralCerts(nil)
			require.Error(t, err)
		})

		t.Run("unlistedHostnameFailsVerification", func(t *testing.T) {
			certs, err := generateEphemeralCerts([]string{"api.pushover.net"})
			require.NoError(t, err)

			pool := x509.NewCertPool()
			require.True(t, pool.AppendCertsFromPEM(certs.caPEM))

			leaf, err := x509.ParseCertificate(certs.tlsCert.Certificate[0])
			require.NoError(t, err)

			_, err = leaf.Verify(x509.VerifyOptions{
				Roots:   pool,
				DNSName: "other.example.com",
			})
			require.Error(t, err)
		})
	})
}

func TestRecorderAndControlAPI(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("recordsHTTPSFormAndMultipartRequests", func(t *testing.T) {
			certs, err := generateEphemeralCerts([]string{"127.0.0.1"})
			require.NoError(t, err)

			rec := NewRecorder()

			httpsSrv := httptest.NewUnstartedServer(rec.UpstreamHandler())
			httpsSrv.TLS = &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{certs.tlsCert},
			}
			httpsSrv.StartTLS()
			t.Cleanup(httpsSrv.Close)

			ctrlSrv := httptest.NewServer(rec.ControlHandler())
			t.Cleanup(ctrlSrv.Close)

			pool := x509.NewCertPool()
			require.True(t, pool.AppendCertsFromPEM(certs.caPEM))
			tlsClient := &http.Client{
				Transport: &http.Transport{
					TLSClientConfig: &tls.Config{
						MinVersion: tls.VersionTLS12,
						RootCAs:    pool,
					},
				},
			}

			// Health endpoint
			healthReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ctrlSrv.URL+"/_health", nil)
			require.NoError(t, err)
			healthResp, err := ctrlSrv.Client().Do(healthReq)
			require.NoError(t, err)
			healthResp.Body.Close()
			assert.Equal(t, http.StatusOK, healthResp.StatusCode)

			// 1. application/x-www-form-urlencoded over TLS
			form := url.Values{"token": {"tok"}, "user": {"usr"}, "message": {"hello"}}
			req1, err := http.NewRequestWithContext(t.Context(), http.MethodPost, httpsSrv.URL+"/1/messages.json?foo=bar", strings.NewReader(form.Encode()))
			require.NoError(t, err)
			req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			resp1, err := tlsClient.Do(req1)
			require.NoError(t, err)
			body1, err := io.ReadAll(resp1.Body)
			require.NoError(t, err)
			resp1.Body.Close()
			assert.Equal(t, http.StatusOK, resp1.StatusCode)
			assert.JSONEq(t, `{"status":1}`, string(body1))

			// 2. multipart/form-data over TLS (with file upload)
			var mpBuf bytes.Buffer
			mpWriter := multipart.NewWriter(&mpBuf)
			require.NoError(t, mpWriter.WriteField("message", "from-multipart"))
			part, err := mpWriter.CreateFormFile("attachment", "snap.png")
			require.NoError(t, err)
			_, err = part.Write([]byte("png-payload"))
			require.NoError(t, err)
			require.NoError(t, mpWriter.Close())

			req2, err := http.NewRequestWithContext(t.Context(), http.MethodPost, httpsSrv.URL+"/1/messages.json", &mpBuf)
			require.NoError(t, err)
			req2.Header.Set("Content-Type", mpWriter.FormDataContentType())

			resp2, err := tlsClient.Do(req2)
			require.NoError(t, err)
			resp2.Body.Close()
			assert.Equal(t, http.StatusOK, resp2.StatusCode)

			// Inspect recorded requests via control API
			listReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ctrlSrv.URL+"/_requests", nil)
			require.NoError(t, err)
			listResp, err := ctrlSrv.Client().Do(listReq)
			require.NoError(t, err)
			defer listResp.Body.Close()
			require.Equal(t, http.StatusOK, listResp.StatusCode)

			var got []RecordedRequest
			require.NoError(t, json.NewDecoder(listResp.Body).Decode(&got))
			require.Len(t, got, 2)

			assert.Equal(t, http.MethodPost, got[0].Method)
			assert.Equal(t, "/1/messages.json", got[0].Path)
			assert.Equal(t, "bar", got[0].Query.Get("foo"))
			assert.Equal(t, "tok", got[0].Form.Get("token"))
			assert.Equal(t, "usr", got[0].Form.Get("user"))
			assert.Equal(t, "hello", got[0].Form.Get("message"))

			assert.Equal(t, "from-multipart", got[1].Form.Get("message"))
			require.Len(t, got[1].Files, 1)
			assert.Equal(t, "attachment", got[1].Files[0].Field)
			assert.Equal(t, "snap.png", got[1].Files[0].Filename)
			assert.Equal(t, int64(len("png-payload")), got[1].Files[0].Size)

			// Clear recorded requests
			delReq, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, ctrlSrv.URL+"/_requests", nil)
			require.NoError(t, err)
			delResp, err := ctrlSrv.Client().Do(delReq)
			require.NoError(t, err)
			delResp.Body.Close()
			assert.Equal(t, http.StatusNoContent, delResp.StatusCode)

			// Verify cleared list returns empty JSON array
			emptyReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ctrlSrv.URL+"/_requests", nil)
			require.NoError(t, err)
			emptyResp, err := ctrlSrv.Client().Do(emptyReq)
			require.NoError(t, err)
			emptyBody, err := io.ReadAll(emptyResp.Body)
			require.NoError(t, err)
			emptyResp.Body.Close()
			assert.JSONEq(t, `[]`, string(emptyBody))
		})

		t.Run("configuredResponseAndOnceMode", func(t *testing.T) {
			rec := NewRecorder()
			upSrv := httptest.NewServer(rec.UpstreamHandler())
			t.Cleanup(upSrv.Close)

			ctrlSrv := httptest.NewServer(rec.ControlHandler())
			t.Cleanup(ctrlSrv.Close)

			// Configure a one-shot 400 response
			cfgBody := `{"status":400,"body":"{\"status\":0,\"errors\":[\"application token is invalid\"]}","once":true}`
			setReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ctrlSrv.URL+"/_response", strings.NewReader(cfgBody))
			require.NoError(t, err)
			setResp, err := ctrlSrv.Client().Do(setReq)
			require.NoError(t, err)
			setResp.Body.Close()
			require.Equal(t, http.StatusOK, setResp.StatusCode)

			// First call gets 400
			call1, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upSrv.URL+"/1/messages.json", nil)
			require.NoError(t, err)
			resp1, err := upSrv.Client().Do(call1)
			require.NoError(t, err)
			body1, err := io.ReadAll(resp1.Body)
			require.NoError(t, err)
			resp1.Body.Close()
			assert.Equal(t, http.StatusBadRequest, resp1.StatusCode)
			assert.Contains(t, string(body1), "application token is invalid")

			// Second call reverts to 200
			call2, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upSrv.URL+"/1/messages.json", nil)
			require.NoError(t, err)
			resp2, err := upSrv.Client().Do(call2)
			require.NoError(t, err)
			resp2.Body.Close()
			assert.Equal(t, http.StatusOK, resp2.StatusCode)
		})

		t.Run("healthcheckSucceeds", func(t *testing.T) {
			rec := NewRecorder()
			ctrlSrv := httptest.NewServer(rec.ControlHandler())
			t.Cleanup(ctrlSrv.Close)

			u, err := url.Parse(ctrlSrv.URL)
			require.NoError(t, err)

			require.NoError(t, runHealthcheck(t.Context(), u.Host))
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("invalidResponseConfigReturns400", func(t *testing.T) {
			rec := NewRecorder()
			ctrlSrv := httptest.NewServer(rec.ControlHandler())
			t.Cleanup(ctrlSrv.Close)

			cases := map[string]string{
				"invalidJSON":   "not-json",
				"invalidStatus": `{"status":999,"body":"bad"}`,
			}

			for name, payload := range cases {
				t.Run(name, func(t *testing.T) {
					req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ctrlSrv.URL+"/_response", strings.NewReader(payload))
					require.NoError(t, err)
					resp, err := ctrlSrv.Client().Do(req)
					require.NoError(t, err)
					resp.Body.Close()
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				})
			}
		})

		t.Run("healthcheckInvalidAddress", func(t *testing.T) {
			err := runHealthcheck(t.Context(), "invalid-addr")
			require.Error(t, err)
		})
	})
}
