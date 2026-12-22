package httpserver

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// Checker validates server readiness (e.g. storage or downstream checks).
type Checker interface {
	Check(ctx context.Context) error
}

// StatusOptions configures the Apprise-compatible GET /status response.
type StatusOptions struct {
	AttachLock       bool
	ConfigLock       bool
	StatefulEnabled  bool
	StatelessEnabled bool
	MaxAttachments   int
	AttachSize       int
	Checker          Checker
}

// StatusDetails mirrors Apprise API's nested status object.
type StatusDetails struct {
	PersistentStorage bool     `json:"persistent_storage"`
	CanWriteConfig    bool     `json:"can_write_config"`
	CanWriteAttach    bool     `json:"can_write_attach"`
	Details           []string `json:"details"`
}

// StatusBody mirrors Apprise API v2.4.0's StatusResponse schema.
type StatusBody struct {
	AttachLock       bool          `json:"attach_lock"`
	ConfigLock       bool          `json:"config_lock"`
	StatefulEnabled  bool          `json:"stateful_enabled"`
	StatelessEnabled bool          `json:"stateless_enabled"`
	Degraded         bool          `json:"degraded"`
	MaxAttachments   int           `json:"max_attachments"`
	AttachSize       int           `json:"attach_size"`
	Status           StatusDetails `json:"status"`
	Privilege        string        `json:"privilege" enum:"admin,user"`
}

// StatusResponse represents the HTTP output for GET /status.
type StatusResponse struct {
	Body StatusBody
}

// RegisterStatus registers GET /status on api.
func RegisterStatus(api huma.API, opts StatusOptions) {
	huma.Register(api, huma.Operation{
		OperationID: "Meta_GetStatus",
		Method:      http.MethodGet,
		Path:        "/status",
		Summary:     "Server Health Check",
		Description: "Performs a health check on the server configuration. Returns 200 if OK, 417 if degraded or unhealthy.",
		Tags:        []string{"Meta"},
	}, StatusHandler(opts))
}

// StatusHandler returns a Huma handler function for GET /status.
func StatusHandler(opts StatusOptions) func(context.Context, *struct{}) (*StatusResponse, error) {
	return func(ctx context.Context, _ *struct{}) (*StatusResponse, error) {
		if opts.Checker != nil {
			if err := opts.Checker.Check(ctx); err != nil {
				return nil, huma.NewError(http.StatusExpectationFailed, err.Error())
			}
		}

		degraded := !opts.StatefulEnabled && !opts.StatelessEnabled
		if degraded {
			return nil, huma.NewError(http.StatusExpectationFailed, "both stateful and stateless modes are disabled")
		}

		return &StatusResponse{
			Body: StatusBody{
				AttachLock:       opts.AttachLock,
				ConfigLock:       opts.ConfigLock,
				StatefulEnabled:  opts.StatefulEnabled,
				StatelessEnabled: opts.StatelessEnabled,
				Degraded:         false,
				MaxAttachments:   opts.MaxAttachments,
				AttachSize:       opts.AttachSize,
				Status: StatusDetails{
					PersistentStorage: opts.StatefulEnabled,
					CanWriteConfig:    opts.StatefulEnabled && !opts.ConfigLock,
					CanWriteAttach:    !opts.AttachLock,
					Details:           []string{"OK"},
				},
				Privilege: "admin",
			},
		}, nil
	}
}
