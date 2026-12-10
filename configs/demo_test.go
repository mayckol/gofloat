package configs

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// demoKeys are well-formed keys (the seeded demo keys of .env.example).
var demoKeys = map[string]string{
	"DEMO_VIEWER_API_KEY":      "gf_test_DemoViewer01_3V4HkCq2P1a4BcyQhwszNlsHXU4GL8lXJ0sA7atef3l1VO0Vv",
	"DEMO_TRACKER_API_KEY":     "gf_test_DemoTracker1_WRay9aAShhxNQxIcMk8vUrVkXgBmEBmVB6itQIq5XW20gEjex",
	"DEMO_OPERATOR_API_KEY":    "gf_test_DemoOperator_HZ7Xj9jrE3OYjaQ9l7WZecYPtVnMj91cVoAyUzpkKnX0Im877",
	"DEMO_FLEET_ADMIN_API_KEY": "gf_test_DemoFleetAdm_RZvcR4VVSBKlp0YunydYCRYtALnJCvalVuSoIPbCUrw0SIg8D",
	"DEMO_ADMIN_API_KEY":       "gf_test_DemoAdmin001_PcZe2rarhTlyXbJultIY1KEkieas9YEZALerXyrOWdv0RMb90",
}

// demoEnv is demoKeys with the given variables added or replaced.
func demoEnv(change map[string]string) func(string) string {
	env := map[string]string{}
	for name, value := range demoKeys {
		env[name] = value
	}
	for name, value := range change {
		env[name] = value
	}
	return func(name string) string { return env[name] }
}

func TestLoadDemoReadsItsSettings(t *testing.T) {
	cfg, err := LoadDemo(demoEnv(nil))

	require.NoError(t, err)
	assert.Equal(t, DemoConfig{
		LogLevel: "info", HTTPPort: 8081, APIURL: "http://127.0.0.1:8080",
		ViewerKey: demoKeys["DEMO_VIEWER_API_KEY"], TrackerKey: demoKeys["DEMO_TRACKER_API_KEY"],
		OperatorKey: demoKeys["DEMO_OPERATOR_API_KEY"], FleetAdminKey: demoKeys["DEMO_FLEET_ADMIN_API_KEY"],
		AdminKey: demoKeys["DEMO_ADMIN_API_KEY"],
	}, cfg)

	cfg, err = LoadDemo(demoEnv(map[string]string{"LOG_LEVEL": "debug", "DEMO_HTTP_PORT": "9000", "DEMO_API_URL": "http://nginx:8080"}))

	require.NoError(t, err)
	assert.Equal(t, "debug", cfg.LogLevel)
	assert.Equal(t, 9000, cfg.HTTPPort)
	assert.Equal(t, "http://nginx:8080", cfg.APIURL)
}

func TestLoadDemoRejectsAnInvalidValueWithoutEchoingIt(t *testing.T) {
	// A wrong checksum: the last character of the viewer key changed.
	badChecksum := demoKeys["DEMO_VIEWER_API_KEY"][:70] + "w"
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing key", map[string]string{"DEMO_ADMIN_API_KEY": ""}, "DEMO_ADMIN_API_KEY: " + apiKeyMessage},
		{"malformed key", map[string]string{"DEMO_TRACKER_API_KEY": "s3cr3t-value"}, "DEMO_TRACKER_API_KEY: " + apiKeyMessage},
		{"key with a wrong checksum", map[string]string{"DEMO_VIEWER_API_KEY": badChecksum}, "DEMO_VIEWER_API_KEY: " + apiKeyMessage},
		{"url with no scheme", map[string]string{"DEMO_API_URL": "nginx:8080"}, "DEMO_API_URL: " + apiURLMessage},
		{"url with another scheme", map[string]string{"DEMO_API_URL": "ftp://s3cr3t-value"}, "DEMO_API_URL: " + apiURLMessage},
		{"port 0", map[string]string{"DEMO_HTTP_PORT": "0"}, "DEMO_HTTP_PORT: must be a whole number from 1 to 65535"},
		{"unknown log level", map[string]string{"LOG_LEVEL": "s3cr3t-value"}, "LOG_LEVEL: must be one of debug info warn error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadDemo(demoEnv(tt.env))

			assert.EqualError(t, err, tt.want)
		})
	}
}

func TestEveryVariableTheDemoReadsIsDocumentedInEnvExample(t *testing.T) {
	var read []string
	getenv := demoEnv(nil)
	_, err := LoadDemo(func(name string) string {
		read = append(read, name)
		return getenv(name)
	})
	require.NoError(t, err)
	require.Len(t, read, 8)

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
