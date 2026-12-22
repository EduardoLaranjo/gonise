package plugins

import (
	"github.com/EduardoLaranjo/gonise/src/internal/notify"
	"github.com/EduardoLaranjo/gonise/src/internal/plugins/pushover"
)

// All returns every built-in notification plugin.
func All() []notify.Plugin {
	return []notify.Plugin{
		pushover.New(),
	}
}
