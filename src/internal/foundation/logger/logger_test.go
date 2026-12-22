package logger_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EduardoLaranjo/gonise/src/internal/foundation/logger"
)

func TestLoggerNew(t *testing.T) {
	t.Run("happyPath", func(t *testing.T) {
		t.Run("defaultJSONInfo", func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logger.New(logger.Config{}, &buf)
			require.NoError(t, err)

			l.Debug("ignored")
			l.Info("hello", "k", "v")

			var entry map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
			assert.Equal(t, "INFO", entry["level"])
			assert.Equal(t, "hello", entry["msg"])
			assert.Equal(t, "v", entry["k"])
		})

		t.Run("textDebug", func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logger.New(logger.Config{Level: "debug", Format: "text"}, &buf)
			require.NoError(t, err)

			l.Debug("trace", "ok", true)

			assert.Contains(t, buf.String(), "level=DEBUG")
			assert.Contains(t, buf.String(), "msg=trace")
		})

		t.Run("fromEnv", func(t *testing.T) {
			t.Setenv("LOG_LEVEL", "warn")
			t.Setenv("LOG_FORMAT", "json")

			var buf bytes.Buffer
			l, err := logger.NewFromEnv(&buf)
			require.NoError(t, err)
			assert.False(t, l.Enabled(t.Context(), slog.LevelInfo))
			assert.True(t, l.Enabled(t.Context(), slog.LevelWarn))
		})
	})

	t.Run("unhappyPath", func(t *testing.T) {
		t.Run("invalidLevel", func(t *testing.T) {
			_, err := logger.New(logger.Config{Level: "verbose"}, &bytes.Buffer{})
			require.Error(t, err)
		})

		t.Run("invalidFormat", func(t *testing.T) {
			_, err := logger.New(logger.Config{Level: "info", Format: "xml"}, &bytes.Buffer{})
			require.Error(t, err)
		})
	})
}
