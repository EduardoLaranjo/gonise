package httpclient

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kelseyhightower/envconfig"
)

const (
	defaultTimeout    = 15 * time.Second
	defaultMaxRetries = 3
	defaultBaseDelay  = 200 * time.Millisecond
	defaultMaxDelay   = 2 * time.Second
	maxDrainBytes     = 4096
)

// Config holds outbound HTTP client and retry settings loaded from environment variables.
type Config struct {
	Timeout    time.Duration `envconfig:"HTTP_CLIENT_TIMEOUT" default:"15s"`
	MaxRetries int           `envconfig:"HTTP_MAX_RETRIES" default:"3"`
	BaseDelay  time.Duration `envconfig:"HTTP_RETRY_BASE_DELAY" default:"200ms"`
	MaxDelay   time.Duration `envconfig:"HTTP_RETRY_MAX_DELAY" default:"2s"`
}

// Option configures an outbound HTTP client with retry behavior.
type Option func(*retryConfig)

type retryConfig struct {
	base       http.RoundTripper
	timeout    time.Duration
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
	jitter     func(max time.Duration) time.Duration
	now        func() time.Time
}

// WithBaseTransport overrides the underlying http.RoundTripper.
func WithBaseTransport(rt http.RoundTripper) Option {
	return func(c *retryConfig) {
		if rt != nil {
			c.base = rt
		}
	}
}

// WithTimeout sets the overall client timeout (covering all retry attempts).
func WithTimeout(d time.Duration) Option {
	return func(c *retryConfig) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithMaxRetries sets the maximum number of retry attempts after the initial try.
func WithMaxRetries(n int) Option {
	return func(c *retryConfig) {
		if n >= 0 {
			c.maxRetries = n
		}
	}
}

// WithBackoff configures the initial and maximum exponential backoff delays.
func WithBackoff(baseDelay, maxDelay time.Duration) Option {
	return func(c *retryConfig) {
		if baseDelay > 0 {
			c.baseDelay = baseDelay
		}
		if maxDelay > 0 {
			c.maxDelay = maxDelay
		}
	}
}

// WithJitterFunc overrides the jitter calculation (primarily for deterministic tests).
func WithJitterFunc(fn func(max time.Duration) time.Duration) Option {
	return func(c *retryConfig) {
		if fn != nil {
			c.jitter = fn
		}
	}
}

// NewFromEnv loads HTTP client retry settings from environment variables and
// constructs a configured *http.Client.
func NewFromEnv(opts ...Option) (*http.Client, error) {
	var cfg Config
	if err := envconfig.Process("", &cfg); err != nil {
		return nil, fmt.Errorf("load http client config: %w", err)
	}

	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("invalid HTTP_CLIENT_TIMEOUT %s: must be positive", cfg.Timeout)
	}
	if cfg.MaxRetries < 0 {
		return nil, fmt.Errorf("invalid HTTP_MAX_RETRIES %d: must be >= 0", cfg.MaxRetries)
	}
	if cfg.BaseDelay <= 0 {
		return nil, fmt.Errorf("invalid HTTP_RETRY_BASE_DELAY %s: must be positive", cfg.BaseDelay)
	}
	if cfg.MaxDelay < cfg.BaseDelay {
		return nil, fmt.Errorf("invalid HTTP_RETRY_MAX_DELAY %s: must be >= base delay %s", cfg.MaxDelay, cfg.BaseDelay)
	}

	allOpts := make([]Option, 0, 3+len(opts))
	allOpts = append(allOpts,
		WithTimeout(cfg.Timeout),
		WithMaxRetries(cfg.MaxRetries),
		WithBackoff(cfg.BaseDelay, cfg.MaxDelay),
	)
	allOpts = append(allOpts, opts...)

	return New(allOpts...), nil
}

// New constructs an *http.Client that retries transient 5xx, 429, and network
// failures using context-aware exponential backoff with full jitter.
func New(opts ...Option) *http.Client {
	cfg := retryConfig{
		base:       http.DefaultTransport,
		timeout:    defaultTimeout,
		maxRetries: defaultMaxRetries,
		baseDelay:  defaultBaseDelay,
		maxDelay:   defaultMaxDelay,
		jitter:     fullJitter,
		now:        time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.maxDelay < cfg.baseDelay {
		cfg.maxDelay = cfg.baseDelay
	}

	return &http.Client{
		Timeout:   cfg.timeout,
		Transport: &retryTransport{cfg: cfg},
	}
}

type retryTransport struct {
	cfg retryConfig
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	canReplay := req.Body == nil || req.GetBody != nil
	if !canReplay || t.cfg.maxRetries == 0 {
		return t.cfg.base.RoundTrip(req)
	}

	ctx := req.Context()

	for attempt := 0; ; attempt++ {
		attemptReq := req.Clone(ctx)
		if attempt > 0 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, fmt.Errorf("replay request body: %w", err)
			}
			attemptReq.Body = body
		}

		resp, err := t.cfg.base.RoundTrip(attemptReq)
		if err != nil {
			if attempt >= t.cfg.maxRetries || ctx.Err() != nil {
				return nil, err
			}

			delay := t.backoffDelay(attempt)
			if err := sleepWithContext(ctx, delay); err != nil {
				return nil, err
			}
			continue
		}

		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError
		if !retryable || attempt >= t.cfg.maxRetries {
			return resp, nil
		}

		delay := t.retryDelay(resp, attempt)
		_, _ = io.CopyN(io.Discard, resp.Body, maxDrainBytes)
		_ = resp.Body.Close()

		if err := sleepWithContext(ctx, delay); err != nil {
			return nil, err
		}
	}
}

func (t *retryTransport) retryDelay(resp *http.Response, attempt int) time.Duration {
	if ra, ok := parseRetryAfter(resp.Header.Get("Retry-After"), t.cfg.now()); ok {
		if ra > t.cfg.maxDelay {
			return t.cfg.maxDelay
		}
		return ra
	}
	return t.backoffDelay(attempt)
}

func (t *retryTransport) backoffDelay(attempt int) time.Duration {
	capDelay := t.cfg.baseDelay
	for range attempt {
		if capDelay >= t.cfg.maxDelay/2 {
			capDelay = t.cfg.maxDelay
			break
		}
		capDelay *= 2
	}
	if capDelay > t.cfg.maxDelay {
		capDelay = t.cfg.maxDelay
	}
	return t.cfg.jitter(capDelay)
}

func fullJitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(max) + 1))
}

func parseRetryAfter(header string, now time.Time) (time.Duration, bool) {
	raw := strings.TrimSpace(header)
	if raw == "" {
		return 0, false
	}

	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0, true
		}
		return time.Duration(secs) * time.Second, true
	}

	if ts, err := http.ParseTime(raw); err == nil {
		d := ts.Sub(now)
		if d < 0 {
			return 0, true
		}
		return d, true
	}

	return 0, false
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
