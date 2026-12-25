package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

const (
	// MaxAttachments bounds the number of uploaded files per request.
	MaxAttachments = 5

	// MaxAttachmentBytes bounds each uploaded attachment (5 MiB, matching Pushover's limit).
	MaxAttachmentBytes = 5 << 20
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
// JSON, form-urlencoded, multipart/form-data, and raw text content types,
// along with Apprise X-Apprise-* headers and query parameter fallbacks.
// Precedence matches Apprise API: payload body > X-Apprise-* header > query parameter.
type SendNotificationRequest struct {
	ContentType    string `header:"Content-Type"`
	HeaderTitle    string `header:"X-Apprise-Title" doc:"Optional message title"`
	HeaderType     string `header:"X-Apprise-Type" doc:"Notification type (info, success, warning, failure)"`
	HeaderFormat   string `header:"X-Apprise-Format" doc:"Message format (text, markdown, html)"`
	HeaderLogLevel string `header:"X-Apprise-Log-Level" doc:"Response log verbosity (trace, debug, info, warning, error, critical)"`

	QueryURLs   []string `query:"urls" doc:"One or more Apprise notification URLs"`
	QueryTitle  string   `query:"title" doc:"Optional message title"`
	QueryBody   string   `query:"body" doc:"Message body to send"`
	QueryType   string   `query:"type" doc:"Notification type (info, success, warning, failure)"`
	QueryFormat string   `query:"format" doc:"Message format (text, markdown, html)"`

	RawBody []byte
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
		Description: "Sends one or more notifications (optionally with file attachments) to the URLs supplied in the payload, query parameters, or APPRISE_STATELESS_URLS.",
		Tags:        []string{"Stateless"},
	}, SendNotification(svc, logger))

	if pathItem := api.OpenAPI().Paths["/notify"]; pathItem != nil && pathItem.Post != nil {
		jsonSchema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[SendNotificationBody](), false, "SendNotificationBody")
		textSchema := &huma.Schema{Type: huma.TypeString}
		pathItem.Post.RequestBody = &huma.RequestBody{
			Required: false,
			Content: map[string]*huma.MediaType{
				"application/json":                  {Schema: jsonSchema},
				"application/x-www-form-urlencoded": {Schema: jsonSchema},
				"multipart/form-data": {
					Schema: &huma.Schema{
						Type: huma.TypeObject,
						Properties: map[string]*huma.Schema{
							"urls":   {Type: huma.TypeString, Description: "One or more Apprise notification URLs"},
							"title":  {Type: huma.TypeString, Description: "Optional message title"},
							"body":   {Type: huma.TypeString, Description: "Message body to send"},
							"type":   {Type: huma.TypeString, Description: "Notification type (info, success, warning, failure)"},
							"format": {Type: huma.TypeString, Description: "Message format (text, markdown, html)"},
							"attach": {
								Type:        huma.TypeString,
								Format:      "binary",
								Description: "File attachment (aliases: attachment, attachments)",
							},
						},
					},
				},
				"text/plain":    {Schema: textSchema},
				"text/markdown": {Schema: textSchema},
				"text/html":     {Schema: textSchema},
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
		var params map[string]string
		if strings.TrimSpace(req.ContentType) != "" {
			var err error
			mediaType, params, err = mime.ParseMediaType(req.ContentType)
			if err != nil {
				return nil, huma.Error400BadRequest("invalid Content-Type header")
			}
			mediaType = strings.ToLower(mediaType)
		}

		var input NotifyInput
		var rawTextDefaultFormat string

		switch mediaType {
		case "application/json":
			if len(bytes.TrimSpace(req.RawBody)) > 0 {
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
		case "multipart/form-data":
			parsed, err := parseMultipartInput(req.RawBody, params["boundary"])
			if err != nil {
				return nil, huma.Error400BadRequest(err.Error())
			}
			input = parsed
		case "text/plain":
			input.Body = string(req.RawBody)
			rawTextDefaultFormat = FormatText
		case "text/markdown":
			input.Body = string(req.RawBody)
			rawTextDefaultFormat = FormatMarkdown
		case "text/html":
			input.Body = string(req.RawBody)
			rawTextDefaultFormat = FormatHTML
		default:
			return nil, huma.Error415UnsupportedMediaType("unsupported Content-Type")
		}

		// Apply Apprise precedence: payload body > X-Apprise-* header > query parameter.
		if len(input.URLs) == 0 {
			input.URLs = req.QueryURLs
		}
		input.Title = firstNonEmpty(input.Title, req.HeaderTitle, req.QueryTitle)
		input.Body = firstNonEmpty(input.Body, req.QueryBody)
		input.Type = firstNonEmpty(input.Type, req.HeaderType, req.QueryType)
		input.Format = firstNonEmpty(input.Format, req.HeaderFormat, req.QueryFormat, rawTextDefaultFormat)
		input.LogLevel = req.HeaderLogLevel

		res, err := svc.Notify(ctx, input)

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

func parseMultipartInput(raw []byte, boundary string) (NotifyInput, error) {
	if strings.TrimSpace(boundary) == "" {
		return NotifyInput{}, errors.New("multipart/form-data missing boundary")
	}

	reader := multipart.NewReader(bytes.NewReader(raw), boundary)
	var input NotifyInput

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return NotifyInput{}, errors.New("invalid multipart/form-data request body")
		}

		field := strings.ToLower(strings.TrimSpace(part.FormName()))
		filename := part.FileName()

		switch {
		case filename != "" || field == "attach" || field == "attachment" || field == "attachments":
			if len(input.Attachments) >= MaxAttachments {
				_ = part.Close()
				return NotifyInput{}, fmt.Errorf("too many attachments: maximum is %d", MaxAttachments)
			}

			data, err := io.ReadAll(io.LimitReader(part, MaxAttachmentBytes+1))
			_ = part.Close()
			if err != nil {
				return NotifyInput{}, errors.New("failed to read attachment")
			}
			if len(data) == 0 {
				return NotifyInput{}, errors.New("attachment must not be empty")
			}
			if len(data) > MaxAttachmentBytes {
				return NotifyInput{}, fmt.Errorf("attachment exceeds maximum size of %d bytes", MaxAttachmentBytes)
			}

			safeName := sanitizeFilename(filename)
			contentType := strings.TrimSpace(part.Header.Get("Content-Type"))
			if contentType == "" || strings.EqualFold(contentType, "application/octet-stream") {
				contentType = http.DetectContentType(data)
			}

			input.Attachments = append(input.Attachments, Attachment{
				Filename:    safeName,
				ContentType: contentType,
				Data:        data,
			})
		default:
			valBytes, err := io.ReadAll(io.LimitReader(part, 1<<20))
			_ = part.Close()
			if err != nil {
				return NotifyInput{}, errors.New("failed to read multipart field")
			}
			val := string(valBytes)

			switch field {
			case "urls":
				if strings.TrimSpace(val) != "" {
					input.URLs = append(input.URLs, val)
				}
			case "title":
				input.Title = val
			case "body":
				input.Body = val
			case "type":
				input.Type = val
			case "format":
				input.Format = val
			}
		}
	}

	return input, nil
}

func sanitizeFilename(name string) string {
	cleaned := strings.NewReplacer("\r", "", "\n", "", "\\", "/").Replace(strings.TrimSpace(name))
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == "/" {
		return "attachment"
	}
	return base
}
