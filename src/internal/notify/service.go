package notify

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const logTimeFormat = "2006-01-02 15:04:05,000"

const (
	severityTrace = iota
	severityDebug
	severityInfo
	severityWarning
	severityError
	severityCritical
)

// NotifyInput holds the validated inputs for sending a stateless notification.
type NotifyInput struct {
	URLs     []string
	Title    string
	Body     string
	Type     string
	Format   string
	LogLevel string
}

// NotifyResult reports delivery outcomes and safe log entries.
type NotifyResult struct {
	Delivered int
	Failed    int
	Details   [][]string
}

// Service coordinates URL parsing, validation, and notification delivery.
type Service struct {
	registry      *Registry
	logger        *slog.Logger
	statelessURLs []string
}

// ServiceOption configures optional Service behavior.
type ServiceOption func(*Service)

// WithStatelessURLs sets default fallback URLs (APPRISE_STATELESS_URLS).
func WithStatelessURLs(urls []string) ServiceOption {
	return func(s *Service) {
		s.statelessURLs = append([]string(nil), urls...)
	}
}

// NewService constructs a notification Service.
func NewService(registry *Registry, logger *slog.Logger, opts ...ServiceOption) *Service {
	if logger == nil {
		logger = slog.Default()
	}

	s := &Service{
		registry: registry,
		logger:   logger,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	return s
}

// Notify validates input, parses all target URLs, and delivers the notification.
func (s *Service) Notify(ctx context.Context, input NotifyInput) (NotifyResult, error) {
	if strings.TrimSpace(input.Body) == "" {
		return NotifyResult{}, &ValidationError{
			Message: "body is required",
			Fields:  []FieldError{{Field: "body", Message: "body is required"}},
		}
	}

	msgType := strings.ToLower(strings.TrimSpace(input.Type))
	switch msgType {
	case "":
		msgType = TypeInfo
	case TypeInfo, TypeSuccess, TypeWarning, TypeFailure:
	default:
		return NotifyResult{}, &ValidationError{
			Message: "type must be info, success, warning or failure",
			Fields:  []FieldError{{Field: "type", Message: "type must be info, success, warning or failure", Value: input.Type}},
		}
	}

	msgFormat := strings.ToLower(strings.TrimSpace(input.Format))
	switch msgFormat {
	case FormatNone, FormatText, FormatMarkdown, FormatHTML:
	default:
		return NotifyResult{}, &ValidationError{
			Message: "format must be text, markdown, or html",
			Fields:  []FieldError{{Field: "format", Message: "format must be text, markdown, or html", Value: input.Format}},
		}
	}

	var minSeverity int
	switch strings.ToLower(strings.TrimSpace(input.LogLevel)) {
	case "", LogLevelInfo:
		minSeverity = severityInfo
	case LogLevelTrace:
		minSeverity = severityTrace
	case LogLevelDebug:
		minSeverity = severityDebug
	case LogLevelWarning, "warn":
		minSeverity = severityWarning
	case LogLevelError:
		minSeverity = severityError
	case LogLevelCritical:
		minSeverity = severityCritical
	default:
		return NotifyResult{}, &ValidationError{
			Message: "log level must be trace, debug, info, warning, error, or critical",
			Fields:  []FieldError{{Field: "header.X-Apprise-Log-Level", Message: "log level must be trace, debug, info, warning, error, or critical", Value: input.LogLevel}},
		}
	}

	urls := input.URLs
	if len(urls) == 0 && len(s.statelessURLs) > 0 {
		urls = s.statelessURLs
	}

	targets, err := s.registry.ParseURLs(urls)
	if err != nil {
		return NotifyResult{}, err
	}

	msg := Message{
		Title:  input.Title,
		Body:   input.Body,
		Type:   msgType,
		Format: msgFormat,
	}

	result := NotifyResult{
		Details: make([][]string, 0, len(targets)),
	}

	for _, pt := range targets {
		now := time.Now().UTC().Format(logTimeFormat)
		if minSeverity <= severityDebug {
			result.Details = append(result.Details, []string{
				"DEBUG",
				now,
				fmt.Sprintf("Dispatching to %s (url %d)", pt.ServiceName, pt.Index),
			})
		}

		if err := pt.Target.Send(ctx, msg); err != nil {
			result.Failed++
			// Errors never carry the URL, which holds credentials.
			s.logger.Error("delivery failed", "target", pt.Index, "service", pt.ServiceName, "error", err)
			if minSeverity <= severityError {
				result.Details = append(result.Details, []string{
					"ERROR",
					now,
					fmt.Sprintf("Failed to send to %s (url %d)", pt.ServiceName, pt.Index),
				})
			}
			continue
		}

		result.Delivered++
		if minSeverity <= severityInfo {
			result.Details = append(result.Details, []string{
				"INFO",
				now,
				fmt.Sprintf("Sent to %s", pt.ServiceName),
			})
		}
	}

	if result.Failed > 0 {
		return result, ErrDeliveryFailed
	}

	s.logger.Info("delivered", "targets", result.Delivered, "type", msg.Type)
	return result, nil
}
