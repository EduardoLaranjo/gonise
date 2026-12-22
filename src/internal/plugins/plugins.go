package plugins

import (
	"github.com/EduardoLaranjo/pover/src/internal/notify"
	"github.com/EduardoLaranjo/pover/src/internal/plugins/pushover"
)

// All returns every built-in notification plugin.
func All() []notify.Plugin {
	return []notify.Plugin{
		pushover.New(),
	}
}
