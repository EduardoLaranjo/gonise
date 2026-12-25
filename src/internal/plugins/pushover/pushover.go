package pushover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/httpclient"
	"github.com/EduardoLaranjo/gonise/src/internal/notify"
)

const (
	// DefaultEndpoint is Pushover's messages API endpoint.
	DefaultEndpoint = "https://api.pushover.net/1/messages.json"

	// Pushover's limits; longer text is cut rather than rejected.
	titleMax           = 250
	messageMax         = 1024
	maxAttachmentBytes = 5 << 20
)

var (
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, `\"`, "\r", "", "\n", "")
	// Apprise's priority names. Emergency (2) needs retry and expire, which gonise
	// does not support yet.
	priorities = map[string]int{
		"low":      -2,
		"moderate": -1,
		"normal":   0,
		"high":     1,
	}
)

// Option configures a Pushover Plugin.
type Option func(*Plugin)

// WithEndpoint overrides the Pushover messages API endpoint.
func WithEndpoint(endpoint string) Option {
	return func(p *Plugin) {
		if endpoint != "" {
			p.endpoint = endpoint
		}
	}
}

// WithHTTPClient overrides the HTTP client used to call Pushover.
func WithHTTPClient(client *http.Client) Option {
	return func(p *Plugin) {
		if client != nil {
			p.client = client
		}
	}
}

// Plugin implements Pushover notifications for pover:// URLs.
type Plugin struct {
	endpoint string
	client   *http.Client
}

// New creates a Pushover plugin targeting DefaultEndpoint unless overridden via options.
func New(opts ...Option) *Plugin {
	p := &Plugin{
		endpoint: DefaultEndpoint,
		client:   httpclient.New(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// Name returns the human-readable notification service name.
func (p *Plugin) Name() string {
	return "Pushover"
}

// Schemes returns the Apprise URL schemes handled by Pushover.
func (p *Plugin) Schemes() []string {
	return []string{"pover"}
}

type target struct {
	p        *Plugin
	user     string
	token    string
	devices  []string
	priority int
	sound    string
	link     string
	linkText string
}

// Parse reads pover://USER_KEY@APP_TOKEN[/DEVICE...][?priority=&sound=&url=&url_title=].
func (p *Plugin) Parse(u *url.URL) (notify.Target, error) {
	if u.User == nil {
		return nil, errors.New("pover URL needs USER_KEY@APP_TOKEN")
	}

	t := &target{p: p, user: u.User.Username(), token: u.Host}

	if _, hasPassword := u.User.Password(); hasPassword {
		return nil, errors.New("pover URL takes USER_KEY@APP_TOKEN, not a password")
	}

	if !keyPattern.MatchString(t.user) {
		return nil, errors.New("pover user key must be 30 letters or digits")
	}

	if !keyPattern.MatchString(t.token) {
		return nil, errors.New("pover app token must be 30 letters or digits")
	}

	for _, d := range strings.Split(u.Path, "/") {
		if d != "" {
			t.devices = append(t.devices, d)
		}
	}

	for key, values := range u.Query() {
		v := values[len(values)-1]

		switch key {
		case "priority":
			prio, err := parsePriority(v)
			if err != nil {
				return nil, err
			}
			t.priority = prio
		case "sound":
			t.sound = v
		case "url":
			t.link = v
		case "url_title":
			t.linkText = v
		default:
			return nil, fmt.Errorf("pover URL has unsupported parameter %q", key)
		}
	}

	return t, nil
}

func parsePriority(v string) (int, error) {
	if prio, ok := priorities[strings.ToLower(v)]; ok {
		return prio, nil
	}

	prio, err := strconv.Atoi(v)
	if err != nil || prio < -2 || prio > 1 {
		return 0, fmt.Errorf("pover priority %q must be low, moderate, normal, high or -2 to 1", v)
	}

	return prio, nil
}

func (t *target) Send(ctx context.Context, m notify.Message) error {
	form := url.Values{
		"token":   {t.token},
		"user":    {t.user},
		"message": {truncate(m.Body, messageMax)},
	}

	if m.Title != "" {
		form.Set("title", truncate(m.Title, titleMax))
	}

	if len(t.devices) > 0 {
		form.Set("device", strings.Join(t.devices, ","))
	}

	if t.priority != 0 {
		form.Set("priority", strconv.Itoa(t.priority))
	}

	if t.sound != "" {
		form.Set("sound", t.sound)
	}

	if t.link != "" {
		form.Set("url", t.link)
	}

	if t.linkText != "" {
		form.Set("url_title", t.linkText)
	}

	if len(m.Attachments) == 0 {
		return t.post(ctx, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	}

	for _, att := range m.Attachments {
		if len(att.Data) > maxAttachmentBytes {
			return fmt.Errorf("pushover: attachment exceeds %d bytes", maxAttachmentBytes)
		}

		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)

		for key, vals := range form {
			for _, v := range vals {
				if err := mw.WriteField(key, v); err != nil {
					return fmt.Errorf("pushover multipart field: %w", err)
				}
			}
		}

		filename := att.Filename
		if filename == "" {
			filename = "attachment"
		}
		contentType := att.ContentType
		if contentType == "" {
			contentType = http.DetectContentType(att.Data)
		}

		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="attachment"; filename="%s"`, quoteEscaper.Replace(filename)))
		header.Set("Content-Type", contentType)

		part, err := mw.CreatePart(header)
		if err != nil {
			return fmt.Errorf("pushover attachment part: %w", err)
		}
		if _, err := part.Write(att.Data); err != nil {
			return fmt.Errorf("pushover attachment write: %w", err)
		}
		if err := mw.Close(); err != nil {
			return fmt.Errorf("pushover multipart close: %w", err)
		}

		if err := t.post(ctx, mw.FormDataContentType(), bytes.NewReader(buf.Bytes())); err != nil {
			return err
		}
	}

	return nil
}

func (t *target) post(ctx context.Context, contentType string, body io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.p.endpoint, body)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", contentType)

	resp, err := t.p.client.Do(req)
	if err != nil {
		// The error text includes the endpoint, never the payload with credentials.
		return fmt.Errorf("pushover request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}

	var reply struct {
		Errors []string `json:"errors"`
	}

	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&reply)

	if len(reply.Errors) > 0 {
		return fmt.Errorf("pushover: %s: %s", resp.Status, strings.Join(reply.Errors, "; "))
	}

	return fmt.Errorf("pushover: %s", resp.Status)
}

// truncate cuts s to at most max characters, ending with an ellipsis when cut.
func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}

	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}
