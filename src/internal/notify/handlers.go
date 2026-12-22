package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// Notifier defines the notification delivery operation needed by SendNotification.
type Notifier interface {
	Notify(ctx context.Context, input NotifyInput) (NotifyResult, error)
}

// URLList accepts either a JSON string (e.g. "pover://..." as sent by Doco-CD)
// or a JSON array of strings (as documented in Apprise API's OpenAPI spec).
type URLList []string

// UnmarshalJSON decodes either a single string or an array of strings into URLList.
func (u *URLList) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*u = nil
		return nil
	}

	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		if single == "" {
			*u = nil
			return nil
		}
		*u = URLList{single}
		return nil
	}

	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return errors.New("urls must be a string or an array of strings")
	}

	*u = URLList(list)
	return nil
}

// Schema registers a oneOf[string, array<string>] OpenAPI schema with Huma.
func (URLList) Schema(_ huma.Registry) *huma.Schema {
	return &huma.Schema{
		Description: "One or more Apprise notification URLs as a string or array of strings.",
		OneOf: []*huma.Schema{
			{Type: huma.TypeString},
			{
				Type:  huma.TypeArray,
				Items: &huma.Schema{Type: huma.TypeString},
			},
		},
	}
}

// SendNotificationRequest represents the HTTP input for POST /notify, including
// Apprise X-Apprise-* headers and query parameter fallbacks.
// Precedence matches Apprise API: payload body > X-Apprise-* header > query parameter.
type SendNotificationRequest struct {
	HeaderTitle    string `header:"X-Apprise-Title" doc:"Optional message title"`
	HeaderType     string `header:"X-Apprise-Type" doc:"Notification type (info, success, warning, failure)"`
	HeaderFormat   string `header:"X-Apprise-Format" doc:"Message format (text, markdown, html)"`
	HeaderLogLevel string `header:"X-Apprise-Log-Level" doc:"Response log verbosity (trace, debug, info, warning, error, critical)"`

	QueryURLs   []string `query:"urls" doc:"One or more Apprise notification URLs"`
	QueryTitle  string   `query:"title" doc:"Optional message title"`
	QueryBody   string   `query:"body" doc:"Message body to send"`
	QueryType   string   `query:"type" doc:"Notification type (info, success, warning, failure)"`
	QueryFormat string   `query:"format" doc:"Message format (text, markdown, html)"`

	Body *SendNotificationBody
}

// SendNotificationBody represents the JSON payload for stateless POST /notify.
// Validation is delegated to the service layer so all validation errors
// consistently return 400 Bad Request (matching Apprise API).
type SendNotificationBody struct {
	URLs   URLList `json:"urls,omitempty" required:"false" doc:"One or more Apprise notification URLs"`
	Title  string  `json:"title,omitempty" required:"false" doc:"Optional message title"`
	Body   string  `json:"body,omitempty" required:"false" doc:"Message body to send"`
	Type   string  `json:"type,omitempty" required:"false" doc:"Notification type (info, success, warning, failure)" example:"info"`
	Format string  `json:"format,omitempty" required:"false" doc:"Message format (text, markdown, html)" example:"text"`
}

// LogResponseBody mirrors Apprise API's LogResponse schema.
type LogResponseBody struct {
	Error   *string    `json:"error" doc:"Error message when delivery fails, or null on success"`
	Details [][]string `json:"details,omitempty" doc:"Log entries formatted as [Level, Date, Message]"`
}

// SendNotificationResponse represents the HTTP output for POST /notify.
type SendNotificationResponse struct {
	Body LogResponseBody
}

// RegisterHandlers registers the stateless notification endpoint on api.
func RegisterHandlers(api huma.API, svc Notifier, logger *slog.Logger) {
	huma.Register(api, huma.Operation{
		OperationID: "Stateless_SendNotification",
		Method:      http.MethodPost,
		Path:        "/notify",
		Summary:     "Send stateless notification",
		Description: "Sends one or more notifications to the URLs supplied in the payload, query parameters, or APPRISE_STATELESS_URLS.",
		Tags:        []string{"Stateless"},
	}, SendNotification(svc, logger))
}

// SendNotification returns a Huma handler function for POST /notify.
func SendNotification(svc Notifier, logger *slog.Logger) func(context.Context, *SendNotificationRequest) (*SendNotificationResponse, error) {
	if logger == nil {
		logger = slog.Default()
	}

	return func(ctx context.Context, req *SendNotificationRequest) (*SendNotificationResponse, error) {
		var body SendNotificationBody
		if req.Body != nil {
			body = *req.Body
		}

		urls := []string(body.URLs)
		if len(urls) == 0 {
			urls = req.QueryURLs
		}

		title := firstNonEmpty(body.Title, req.HeaderTitle, req.QueryTitle)
		msgBody := firstNonEmpty(body.Body, req.QueryBody)
		msgType := firstNonEmpty(body.Type, req.HeaderType, req.QueryType)
		msgFormat := firstNonEmpty(body.Format, req.HeaderFormat, req.QueryFormat)

		res, err := svc.Notify(ctx, NotifyInput{
			URLs:     urls,
			Title:    title,
			Body:     msgBody,
			Type:     msgType,
			Format:   msgFormat,
			LogLevel: req.HeaderLogLevel,
		})

		var valErr *ValidationError
		if errors.As(err, &valErr) {
			details := make([]error, 0, len(valErr.Fields))
			for _, f := range valErr.Fields {
				location := "body"
				if strings.Contains(f.Field, ".") {
					location = f.Field
				} else if f.Field != "" {
					location = "body." + f.Field
				}
				details = append(details, &huma.ErrorDetail{
					Location: location,
					Message:  f.Message,
					Value:    f.Value,
				})
			}
			return nil, huma.Error400BadRequest(valErr.Error(), details...)
		}

		if errors.Is(err, ErrDeliveryFailed) {
			return nil, huma.NewError(http.StatusFailedDependency, err.Error())
		}

		if err != nil {
			logger.Error("handling notify request", "error", err)
			return nil, huma.Error500InternalServerError("internal server error")
		}

		return &SendNotificationResponse{
			Body: LogResponseBody{
				Error:   nil,
				Details: res.Details,
			},
		}, nil
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
