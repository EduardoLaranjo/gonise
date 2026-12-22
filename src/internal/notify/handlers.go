package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"reflect"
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

// SendNotificationRequest represents the HTTP input for POST /notify across
// JSON, form-urlencoded, and raw text content types.
type SendNotificationRequest struct {
	ContentType string `header:"Content-Type"`
	RawBody     []byte
}

// SendNotificationBody represents the structured payload for stateless POST /notify.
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
		Description: "Sends one or more notifications to the URLs supplied in the payload or APPRISE_STATELESS_URLS.",
		Tags:        []string{"Stateless"},
	}, SendNotification(svc, logger))

	if pathItem := api.OpenAPI().Paths["/notify"]; pathItem != nil && pathItem.Post != nil {
		jsonSchema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[SendNotificationBody](), false, "SendNotificationBody")
		textSchema := &huma.Schema{Type: huma.TypeString}
		pathItem.Post.RequestBody = &huma.RequestBody{
			Required: true,
			Content: map[string]*huma.MediaType{
				"application/json":                  {Schema: jsonSchema},
				"application/x-www-form-urlencoded": {Schema: jsonSchema},
				"text/plain":                        {Schema: textSchema},
				"text/markdown":                     {Schema: textSchema},
				"text/html":                         {Schema: textSchema},
			},
		}
	}
}

// SendNotification returns a Huma handler function for POST /notify.
func SendNotification(svc Notifier, logger *slog.Logger) func(context.Context, *SendNotificationRequest) (*SendNotificationResponse, error) {
	if logger == nil {
		logger = slog.Default()
	}

	return func(ctx context.Context, req *SendNotificationRequest) (*SendNotificationResponse, error) {
		mediaType := "application/json"
		if strings.TrimSpace(req.ContentType) != "" {
			parsed, _, err := mime.ParseMediaType(req.ContentType)
			if err != nil {
				return nil, huma.Error400BadRequest("invalid Content-Type header")
			}
			mediaType = strings.ToLower(parsed)
		}

		var input NotifyInput
		switch mediaType {
		case "application/json":
			var body SendNotificationBody
			if err := json.Unmarshal(req.RawBody, &body); err != nil {
				return nil, huma.Error400BadRequest("invalid JSON request body")
			}
			input = NotifyInput{
				URLs:   []string(body.URLs),
				Title:  body.Title,
				Body:   body.Body,
				Type:   body.Type,
				Format: body.Format,
			}
		case "application/x-www-form-urlencoded":
			values, err := url.ParseQuery(string(req.RawBody))
			if err != nil {
				return nil, huma.Error400BadRequest("invalid form-encoded request body")
			}
			input = NotifyInput{
				URLs:   values["urls"],
				Title:  values.Get("title"),
				Body:   values.Get("body"),
				Type:   values.Get("type"),
				Format: values.Get("format"),
			}
		case "text/plain":
			input = NotifyInput{
				Body:   string(req.RawBody),
				Format: FormatText,
			}
		case "text/markdown":
			input = NotifyInput{
				Body:   string(req.RawBody),
				Format: FormatMarkdown,
			}
		case "text/html":
			input = NotifyInput{
				Body:   string(req.RawBody),
				Format: FormatHTML,
			}
		default:
			return nil, huma.Error415UnsupportedMediaType("unsupported Content-Type")
		}

		res, err := svc.Notify(ctx, input)

		var valErr *ValidationError
		if errors.As(err, &valErr) {
			details := make([]error, 0, len(valErr.Fields))
			for _, f := range valErr.Fields {
				location := "body"
				if f.Field != "" {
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
