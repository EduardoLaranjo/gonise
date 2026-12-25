package plugins

import (
	"net/http"

	"github.com/EduardoLaranjo/gonise/src/internal/notify"
	"github.com/EduardoLaranjo/gonise/src/internal/plugins/pushover"
)

// All returns every built-in notification plugin, configured with client when non-nil.
func All(client *http.Client) []notify.Plugin {
	return []notify.Plugin{
		pushover.New(pushover.WithHTTPClient(client)),
	}
}
