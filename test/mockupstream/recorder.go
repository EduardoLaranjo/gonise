package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

const (
	defaultStatus      = http.StatusOK
	defaultContentType = "application/json"
	defaultBody        = `{"status":1}`
	maxRecordedBody    = 10 << 20
)

// RecordedFile holds metadata about a single uploaded multipart file part.
type RecordedFile struct {
	Field       string `json:"field"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size"`
}

// RecordedRequest holds one HTTP request captured by the mock upstream server.
type RecordedRequest struct {
	Method  string              `json:"method"`
	Host    string              `json:"host"`
	Path    string              `json:"path"`
	Query   url.Values          `json:"query,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	RawBody string              `json:"raw_body"`
	Form    url.Values          `json:"form,omitempty"`
	Files   []RecordedFile      `json:"files,omitempty"`
}

// ResponseConfig configures what the recording server returns to upstream callers.
type ResponseConfig struct {
	Status      int    `json:"status"`
	Body        string `json:"body"`
	ContentType string `json:"content_type,omitempty"`
	Once        bool   `json:"once,omitempty"`
}

// Recorder stores incoming upstream requests and serves configurable responses.
type Recorder struct {
	mu       sync.Mutex
	requests []RecordedRequest
	response ResponseConfig
}

// NewRecorder returns a Recorder initialized with Pushover's default 200 OK reply.
func NewRecorder() *Recorder {
	return &Recorder{
		requests: make([]RecordedRequest, 0),
		response: ResponseConfig{
			Status:      defaultStatus,
			Body:        defaultBody,
			ContentType: defaultContentType,
		},
	}
}

// UpstreamHandler returns the handler that records all incoming upstream requests.
func (rec *Recorder) UpstreamHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxRecordedBody))

		form, files := parseRequestForm(r, raw)

		headers := make(map[string][]string, len(r.Header))
		for k, vals := range r.Header {
			headers[k] = append([]string(nil), vals...)
		}

		entry := RecordedRequest{
			Method:  r.Method,
			Host:    r.Host,
			Path:    r.URL.Path,
			Query:   r.URL.Query(),
			Headers: headers,
			RawBody: string(raw),
			Form:    form,
			Files:   files,
		}

		rec.mu.Lock()
		rec.requests = append(rec.requests, entry)
		resp := rec.response
		if resp.Once {
			rec.response = ResponseConfig{
				Status:      defaultStatus,
				Body:        defaultBody,
				ContentType: defaultContentType,
			}
		}
		rec.mu.Unlock()

		ct := resp.ContentType
		if ct == "" {
			ct = defaultContentType
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(resp.Status)
		_, _ = io.WriteString(w, resp.Body)
	})
}

// ControlHandler returns the HTTP control API handler for managing recorded
// requests and configured upstream responses.
func (rec *Recorder) ControlHandler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /_health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})

	mux.HandleFunc("GET /_requests", func(w http.ResponseWriter, _ *http.Request) {
		rec.mu.Lock()
		snapshot := make([]RecordedRequest, len(rec.requests))
		copy(snapshot, rec.requests)
		rec.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	})

	mux.HandleFunc("DELETE /_requests", func(w http.ResponseWriter, _ *http.Request) {
		rec.mu.Lock()
		rec.requests = rec.requests[:0]
		rec.mu.Unlock()

		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /_response", func(w http.ResponseWriter, r *http.Request) {
		var cfg ResponseConfig
		if err := json.NewDecoder(io.LimitReader(r.Body, maxRecordedBody)).Decode(&cfg); err != nil {
			http.Error(w, "invalid json body", http.StatusBadRequest)
			return
		}

		if cfg.Status < 100 || cfg.Status > 599 {
			http.Error(w, "status must be between 100 and 599", http.StatusBadRequest)
			return
		}

		if cfg.ContentType == "" {
			cfg.ContentType = defaultContentType
		}

		rec.mu.Lock()
		rec.response = cfg
		rec.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(cfg)
	})

	mux.HandleFunc("DELETE /_response", func(w http.ResponseWriter, _ *http.Request) {
		rec.mu.Lock()
		rec.response = ResponseConfig{
			Status:      defaultStatus,
			Body:        defaultBody,
			ContentType: defaultContentType,
		}
		rec.mu.Unlock()

		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

func parseRequestForm(r *http.Request, raw []byte) (url.Values, []RecordedFile) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, nil
	}

	switch strings.ToLower(mediaType) {
	case "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, nil
		}
		return values, nil
	case "multipart/form-data":
		clone := r.Clone(r.Context())
		clone.Body = io.NopCloser(bytes.NewReader(raw))
		if err := clone.ParseMultipartForm(maxRecordedBody); err != nil || clone.MultipartForm == nil {
			return nil, nil
		}
		values := make(url.Values, len(clone.MultipartForm.Value))
		for k, v := range clone.MultipartForm.Value {
			values[k] = append([]string(nil), v...)
		}
		var files []RecordedFile
		for field, headers := range clone.MultipartForm.File {
			for _, fh := range headers {
				files = append(files, RecordedFile{
					Field:       field,
					Filename:    fh.Filename,
					ContentType: fh.Header.Get("Content-Type"),
					Size:        fh.Size,
				})
			}
		}
		return values, files
	default:
		return nil, nil
	}
}
