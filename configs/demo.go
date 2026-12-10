package configs

import (
	"fmt"

	z "github.com/Oudwins/zog"

	"github.com/mayckol/gofloat/internal/entity"
)

// DemoConfig holds the validated settings of the demo web UI (cmd/demo). It reads none of the api's
// variables: the demo reaches the API over HTTP, like any client.
type DemoConfig struct {
	LogLevel string
	HTTPPort int
	// APIURL is where the demo calls the API, such as http://nginx:8080.
	APIURL string
	// The demo key of each role. They are secrets for the demo server only: never log them, never send
	// them to a browser.
	ViewerKey, TrackerKey, OperatorKey, FleetAdminKey, AdminKey string
}

type rawDemoConfig struct {
	LogLevel      string `env:"LOG_LEVEL"`
	HTTPPort      string `env:"DEMO_HTTP_PORT"`
	APIURL        string `env:"DEMO_API_URL"`
	ViewerKey     string `env:"DEMO_VIEWER_API_KEY"`
	TrackerKey    string `env:"DEMO_TRACKER_API_KEY"`
	OperatorKey   string `env:"DEMO_OPERATOR_API_KEY"`
	FleetAdminKey string `env:"DEMO_FLEET_ADMIN_API_KEY"`
	AdminKey      string `env:"DEMO_ADMIN_API_KEY"`
}

const (
	apiURLMessage = "must be an http:// or https:// URL with a host"
	apiKeyMessage = "must be set to a well-formed API key"
)

var demoSchema = z.Struct(z.Shape{
	"LogLevel":      z.String().OneOf(logLevels, z.Message("must be one of "+joinedLogLevels)).Default("info"),
	"HTTPPort":      wholeNumberSchema("8081", portRange, "must be a whole number from 1 to 65535"),
	"APIURL":        z.String().Default("http://127.0.0.1:8080").TestFunc(isHTTPURL, z.Message(apiURLMessage)),
	"ViewerKey":     apiKeySchema(),
	"TrackerKey":    apiKeySchema(),
	"OperatorKey":   apiKeySchema(),
	"FleetAdminKey": apiKeySchema(),
	"AdminKey":      apiKeySchema(),
})

// LoadDemo validates the demo's variables that getenv returns. An unset or empty variable takes its
// default; the five keys have none. Values are used as given: no trimming and no case folding.
func LoadDemo(getenv func(name string) string) (DemoConfig, error) {
	var raw rawDemoConfig
	if issues := demoSchema.Parse(envProvider{getenv: getenv}, &raw); len(issues) > 0 {
		return DemoConfig{}, invalidVariables(issues)
	}
	port, err := convertWholeNumber("DEMO_HTTP_PORT", raw.HTTPPort, portRange)
	if err != nil {
		return DemoConfig{}, fmt.Errorf("convert validated variables: %w", err)
	}
	return DemoConfig{
		LogLevel:      raw.LogLevel,
		HTTPPort:      int(port),
		APIURL:        raw.APIURL,
		ViewerKey:     raw.ViewerKey,
		TrackerKey:    raw.TrackerKey,
		OperatorKey:   raw.OperatorKey,
		FleetAdminKey: raw.FleetAdminKey,
		AdminKey:      raw.AdminKey,
	}, nil
}

func apiKeySchema() *z.StringSchema[string] {
	return z.String().Required(z.Message(apiKeyMessage)).TestFunc(func(value *string, _ z.Ctx) bool {
		_, err := entity.ParseKey(*value)
		return err == nil
	}, z.Message(apiKeyMessage))
}

func isHTTPURL(value *string, ctx z.Ctx) bool {
	return *value != "" && isEmptyOrHTTPURL(value, ctx)
}
