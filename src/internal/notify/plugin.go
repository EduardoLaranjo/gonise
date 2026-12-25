package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Notification types matching Apprise's NotificationType enum.
const (
	TypeInfo    = "info"
	TypeSuccess = "success"
	TypeWarning = "warning"
	TypeFailure = "failure"
)

// Notification formats matching Apprise's NotificationFormat enum.
const (
	FormatNone     = ""
	FormatText     = "text"
	FormatMarkdown = "markdown"
	FormatHTML     = "html"
)

// Response log levels matching Apprise's X-Apprise-Log-Level values.
const (
	LogLevelTrace    = "trace"
	LogLevelDebug    = "debug"
	LogLevelInfo     = "info"
	LogLevelWarning  = "warning"
	LogLevelError    = "error"
	LogLevelCritical = "critical"
)

// ErrDeliveryFailed indicates that one or more targets failed to deliver.
var ErrDeliveryFailed = errors.New("one or more notifications could not be sent")

// FieldError describes a single request validation error.
// Value MUST NOT be set for fields that may contain credentials (such as urls).
type FieldError struct {
	Field   string
	Message string
	Value   any
}

// ValidationError collects one or more client input validation errors.
type ValidationError struct {
	Message string
	Fields  []FieldError
}

func (e *ValidationError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if len(e.Fields) > 0 {
		return e.Fields[0].Message
	}
	return "validation failed"
}

// Attachment represents an uploaded file forwarded with a notification.
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// Message is a normalized notification payload delivered to a Target.
type Message struct {
	Title       string
	Body        string
	Type        string
	Format      string
	Attachments []Attachment
}

// Target is one parsed notify URL, ready to deliver messages.
type Target interface {
	Send(ctx context.Context, msg Message) error
}

// Plugin implements one Apprise notification service and its URL schemes.
type Plugin interface {
	Name() string
	Schemes() []string
	Parse(u *url.URL) (Target, error)
}

// ParsedTarget pairs a parsed Target with its non-sensitive metadata.
type ParsedTarget struct {
	Index       int
	ServiceName string
	Target      Target
}

// Registry maps URL schemes to registered notification plugins.
type Registry struct {
	plugins  []Plugin
	byScheme map[string]Plugin
}

// NewRegistry creates a Registry from plugins and rejects duplicate or empty URL schemes.
func NewRegistry(plugins ...Plugin) (*Registry, error) {
	reg := &Registry{
		plugins:  make([]Plugin, 0, len(plugins)),
		byScheme: make(map[string]Plugin, len(plugins)),
	}

	for _, p := range plugins {
		name := strings.TrimSpace(p.Name())
		if name == "" {
			return nil, errors.New("plugin has empty name")
		}

		schemes := p.Schemes()
		if len(schemes) == 0 {
			return nil, fmt.Errorf("plugin %q registers no URL schemes", name)
		}

		for _, raw := range schemes {
			scheme := strings.ToLower(strings.TrimSpace(raw))
			if scheme == "" {
				return nil, fmt.Errorf("plugin %q has empty URL scheme", name)
			}
			if existing, exists := reg.byScheme[scheme]; exists {
				return nil, fmt.Errorf("duplicate scheme %q registered by %q and %q", scheme, existing.Name(), name)
			}
			reg.byScheme[scheme] = p
		}

		reg.plugins = append(reg.plugins, p)
	}

	return reg, nil
}

// ParseURLs splits Apprise URL entries on commas and whitespace, parses each
// URL through its matching plugin, and reports errors strictly by position so
// credentials never appear in errors.
func (r *Registry) ParseURLs(entries []string) ([]ParsedTarget, error) {
	var fields []string
	for _, raw := range entries {
		parts := strings.FieldsFunc(raw, func(ch rune) bool {
			return ch == ',' || ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
		})
		fields = append(fields, parts...)
	}

	if len(fields) == 0 {
		return nil, &ValidationError{
			Message: "urls is required",
			Fields:  []FieldError{{Field: "urls", Message: "urls is required"}},
		}
	}

	targets := make([]ParsedTarget, 0, len(fields))
	for i, f := range fields {
		pos := "url " + strconv.Itoa(i)

		u, err := url.Parse(f)
		if err != nil {
			return nil, &ValidationError{
				Message: pos + " is not a valid URL",
				Fields:  []FieldError{{Field: "urls", Message: pos + " is not a valid URL"}},
			}
		}

		scheme := strings.ToLower(u.Scheme)
		p, ok := r.byScheme[scheme]
		if !ok {
			msg := pos + " has an unsupported scheme " + u.Scheme
			return nil, &ValidationError{
				Message: msg,
				Fields:  []FieldError{{Field: "urls", Message: msg}},
			}
		}

		t, err := p.Parse(u)
		if err != nil {
			msg := pos + ": " + err.Error()
			return nil, &ValidationError{
				Message: msg,
				Fields:  []FieldError{{Field: "urls", Message: msg}},
			}
		}

		targets = append(targets, ParsedTarget{
			Index:       i,
			ServiceName: p.Name(),
			Target:      t,
		})
	}

	return targets, nil
}
