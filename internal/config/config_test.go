package config

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fromMap(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func TestLoadReadsTheLogLevel(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unset gives info", map[string]string{}, "info"},
		{"empty gives info", map[string]string{"LOG_LEVEL": ""}, "info"},
		{"debug", map[string]string{"LOG_LEVEL": "debug"}, "debug"},
		{"info", map[string]string{"LOG_LEVEL": "info"}, "info"},
		{"warn", map[string]string{"LOG_LEVEL": "warn"}, "warn"},
		{"error", map[string]string{"LOG_LEVEL": "error"}, "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(fromMap(tt.env))

			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.LogLevel)
		})
	}
}

func TestLoadRejectsAnInvalidLogLevelWithoutEchoingIt(t *testing.T) {
	// INFO and " info" differ from a valid level only by case and by a space: no folding, no trimming.
	// The whole message is compared, so the rejected value cannot appear in it.
	for _, value := range []string{"loud", "INFO", " info", "s3cr3t-value"} {
		t.Run(value, func(t *testing.T) {
			_, err := Load(fromMap(map[string]string{"LOG_LEVEL": value}))

			assert.EqualError(t, err, "LOG_LEVEL: must be one of debug info warn error")
		})
	}
}

func TestEveryVariableTheSchemaReadsIsDocumentedInEnvExample(t *testing.T) {
	var read []string
	_, err := Load(func(name string) string {
		read = append(read, name)
		return ""
	})
	require.NoError(t, err)
	require.NotEmpty(t, read, "the schema reads no variable")

	example, err := os.ReadFile("../../.env.example")
	require.NoError(t, err)
	lines := strings.Split(string(example), "\n")

	for _, name := range read {
		assert.True(t, isDocumented(lines, name), "%s needs a comment line right above its %s= line in .env.example", name, name)
	}
}

func isDocumented(lines []string, name string) bool {
	for i := 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], name+"=") && strings.HasPrefix(lines[i-1], "#") {
			return true
		}
	}
	return false
}
