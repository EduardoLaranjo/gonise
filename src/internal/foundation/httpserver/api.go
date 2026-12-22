package httpserver

import (
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
)

var configureErrorOnce sync.Once

// APIError is an Apprise-compatible Huma error model. It carries the "error"
// field expected by Apprise API clients (such as Doco-CD) alongside structured
// Huma error metadata and per-field details.
type APIError struct {
	Err    string              `json:"error" doc:"Human-readable error message"`
	Title  string              `json:"title,omitempty" doc:"Short HTTP status summary"`
	Status int                 `json:"status,omitempty" doc:"HTTP status code"`
	Detail string              `json:"detail,omitempty" doc:"Detailed error explanation"`
	Errors []*huma.ErrorDetail `json:"errors,omitempty" doc:"Optional list of individual error details"`
}

// Error satisfies the error interface.
func (e *APIError) Error() string {
	return e.Err
}

// GetStatus satisfies huma.StatusError.
func (e *APIError) GetStatus() int {
	return e.Status
}

// ConfigureErrorModel installs APIError as Huma's error constructor.
func ConfigureErrorModel() {
	configureErrorOnce.Do(func() {
		huma.NewError = newAPIError
	})
}

func newAPIError(status int, msg string, errs ...error) huma.StatusError {
	var details []*huma.ErrorDetail
	for _, err := range errs {
		if err == nil {
			continue
		}
		if detailer, ok := err.(huma.ErrorDetailer); ok {
			details = append(details, detailer.ErrorDetail())
			continue
		}
		details = append(details, &huma.ErrorDetail{Message: err.Error()})
	}

	return &APIError{
		Err:    msg,
		Title:  http.StatusText(status),
		Status: status,
		Detail: msg,
		Errors: details,
	}
}

// NewAPI constructs a Huma API backed by chi with Apprise-compatible error handling.
func NewAPI(router chi.Router, title, version string) huma.API {
	ConfigureErrorModel()
	cfg := huma.DefaultConfig(title, version)
	return humachi.New(router, cfg)
}

// RequestLogger logs completed HTTP requests using slog.
// It logs only method, path, status, and duration — never bodies or query strings,
// because notify URLs and parameters can carry credentials.
func RequestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

			next.ServeHTTP(rw, r)

			logger.Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rw.status,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		})
	}
}

// MaxBodyBytes limits request body size to limit bytes.
func MaxBodyBytes(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if limit > 0 && r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}
