package configs

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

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

func TestLoadReadsTheHTTPSettings(t *testing.T) {
	defaults := Config{LogLevel: "info", HTTPPort: 8080, HTTPRequestTimeout: 10 * time.Second, HTTPMaxBodyBytes: 1048576, HTTPMaxInFlight: 100, ShutdownDrainDelay: 3 * time.Second}
	tests := []struct {
		name   string
		env    map[string]string
		change func(*Config) // what differs from the defaults; nil when nothing does
	}{
		{"defaults", map[string]string{}, nil},
		{"empty values take the defaults", map[string]string{"HTTP_PORT": "", "HTTP_REQUEST_TIMEOUT": "", "HTTP_MAX_BODY_BYTES": "", "HTTP_MAX_IN_FLIGHT": "", "SHUTDOWN_DRAIN_DELAY": ""}, nil},
		{"lowest port", map[string]string{"HTTP_PORT": "1"}, func(c *Config) { c.HTTPPort = 1 }},
		{"highest port", map[string]string{"HTTP_PORT": "65535"}, func(c *Config) { c.HTTPPort = 65535 }},
		{"timeout in milliseconds", map[string]string{"HTTP_REQUEST_TIMEOUT": "250ms"}, func(c *Config) { c.HTTPRequestTimeout = 250 * time.Millisecond }},
		{"body limit and in-flight of 1", map[string]string{"HTTP_MAX_BODY_BYTES": "1", "HTTP_MAX_IN_FLIGHT": "1"}, func(c *Config) { c.HTTPMaxBodyBytes, c.HTTPMaxInFlight = 1, 1 }},
		{"largest int64 body limit", map[string]string{"HTTP_MAX_BODY_BYTES": "9223372036854775807"}, func(c *Config) { c.HTTPMaxBodyBytes = math.MaxInt64 }},
		{"drain delay 0s turns the wait off", map[string]string{"SHUTDOWN_DRAIN_DELAY": "0s"}, func(c *Config) { c.ShutdownDrainDelay = 0 }},
		{"drain delay in milliseconds", map[string]string{"SHUTDOWN_DRAIN_DELAY": "500ms"}, func(c *Config) { c.ShutdownDrainDelay = 500 * time.Millisecond }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := defaults
			if tt.change != nil {
				tt.change(&want)
			}

			cfg, err := Load(fromMap(tt.env))

			require.NoError(t, err)
			assert.Equal(t, want, cfg)
		})
	}
}

func TestLoadRejectsAnInvalidHTTPSettingWithOneItemAndWithoutEchoingIt(t *testing.T) {
	const portMessage = "HTTP_PORT: must be a whole number from 1 to 65535"
	const timeoutMessage = "HTTP_REQUEST_TIMEOUT: must be a positive duration with a unit, like 10s or 500ms"
	const bodyMessage = "HTTP_MAX_BODY_BYTES: must be a whole number of at least 1"
	const inFlightMessage = "HTTP_MAX_IN_FLIGHT: must be a whole number of at least 1"
	const drainDelayMessage = "SHUTDOWN_DRAIN_DELAY: must be a zero or positive duration with a unit, like 3s or 500ms"
	tests := []struct {
		name, variable, value, want string
	}{
		{"port 0", "HTTP_PORT", "0", portMessage},
		{"port 65536", "HTTP_PORT", "65536", portMessage},
		{"port text", "HTTP_PORT", "abc", portMessage},
		{"port with plus sign", "HTTP_PORT", "+80", portMessage},
		{"port with leading space", "HTTP_PORT", " 80", portMessage},
		{"port above int64", "HTTP_PORT", "99999999999999999999", portMessage},
		{"timeout text", "HTTP_REQUEST_TIMEOUT", "abc", timeoutMessage},
		{"timeout 0s", "HTTP_REQUEST_TIMEOUT", "0s", timeoutMessage},
		{"timeout negative", "HTTP_REQUEST_TIMEOUT", "-1s", timeoutMessage},
		{"timeout without a unit", "HTTP_REQUEST_TIMEOUT", "10", timeoutMessage},
		{"body limit 0", "HTTP_MAX_BODY_BYTES", "0", bodyMessage},
		{"body limit negative", "HTTP_MAX_BODY_BYTES", "-1", bodyMessage},
		{"body limit above int64", "HTTP_MAX_BODY_BYTES", "9223372036854775808", bodyMessage},
		{"in-flight 0", "HTTP_MAX_IN_FLIGHT", "0", inFlightMessage},
		{"in-flight negative", "HTTP_MAX_IN_FLIGHT", "-1", inFlightMessage},
		{"drain delay negative", "SHUTDOWN_DRAIN_DELAY", "-1s", drainDelayMessage},
		{"drain delay without a unit", "SHUTDOWN_DRAIN_DELAY", "3", drainDelayMessage},
		{"drain delay text", "SHUTDOWN_DRAIN_DELAY", "abc", drainDelayMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(fromMap(map[string]string{tt.variable: tt.value}))

			assert.EqualError(t, err, tt.want)
		})
	}
}

func TestLoadReportsEveryInvalidVariable(t *testing.T) {
	_, err := Load(fromMap(map[string]string{"HTTP_PORT": "0", "HTTP_MAX_IN_FLIGHT": "0"}))

	require.Error(t, err)
	items := strings.Split(err.Error(), "\n")
	assert.ElementsMatch(t, []string{
		"HTTP_PORT: must be a whole number from 1 to 65535",
		"HTTP_MAX_IN_FLIGHT: must be a whole number of at least 1",
	}, items)
}

// The schema never lets these values through; they stand for a schema and a conversion that disagree.
func TestConvertReturnsAValueTheSchemaShouldHaveRejected(t *testing.T) {
	valid := rawConfig{LogLevel: "info", HTTPPort: "8080", HTTPRequestTimeout: "10s", HTTPMaxBodyBytes: "1048576", HTTPMaxInFlight: "100", ShutdownDrainDelay: "3s"}
	tests := []struct {
		name   string
		change func(*rawConfig)
		want   string
	}{
		{"port out of range", func(r *rawConfig) { r.HTTPPort = "65536" }, "HTTP_PORT"},
		{"body limit of 0", func(r *rawConfig) { r.HTTPMaxBodyBytes = "0" }, "HTTP_MAX_BODY_BYTES"},
		{"in-flight limit that is not a number", func(r *rawConfig) { r.HTTPMaxInFlight = "many" }, "HTTP_MAX_IN_FLIGHT"},
		{"timeout without a unit", func(r *rawConfig) { r.HTTPRequestTimeout = "10" }, "time: missing unit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := valid
			tt.change(&raw)

			_, err := convert(raw)

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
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

	example, err := os.ReadFile("../.env.example")
	require.NoError(t, err)
	lines := strings.Split(string(example), "\n")

	for _, name := range read {
		block, found := commentBlockAbove(lines, name)
		require.True(t, found, "%s= is missing in .env.example", name)
		assert.True(t, hasLine(block, "# Allowed values:"), "%s needs an '# Allowed values:' line in the comment block above it", name)
		assert.True(t, hasLine(block, "# Default:"), "%s needs a '# Default:' line in the comment block above it", name)
	}
}

// commentBlockAbove returns the comment lines right above the NAME= line.
func commentBlockAbove(lines []string, name string) ([]string, bool) {
	for i, line := range lines {
		if !strings.HasPrefix(line, name+"=") {
			continue
		}
		start := i
		for start > 0 && strings.HasPrefix(lines[start-1], "#") {
			start--
		}
		return lines[start:i], true
	}
	return nil, false
}

func hasLine(block []string, prefix string) bool {
	for _, line := range block {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
