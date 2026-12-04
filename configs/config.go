// Package config reads the process configuration from environment variables
// and validates it with one Zog schema.
package configs

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	z "github.com/Oudwins/zog"
	p "github.com/Oudwins/zog/pkgs/internals"
)

// Config holds the validated settings.
type Config struct {
	LogLevel           string
	HTTPPort           int
	HTTPRequestTimeout time.Duration
	HTTPMaxBodyBytes   int64
	HTTPMaxInFlight    int
}

// rawConfig is what the schema parses: every variable as a string, so each rule
// can carry its own message. Each field names its variable in the env tag.
type rawConfig struct {
	LogLevel           string `env:"LOG_LEVEL"`
	HTTPPort           string `env:"HTTP_PORT"`
	HTTPRequestTimeout string `env:"HTTP_REQUEST_TIMEOUT"`
	HTTPMaxBodyBytes   string `env:"HTTP_MAX_BODY_BYTES"`
	HTTPMaxInFlight    string `env:"HTTP_MAX_IN_FLIGHT"`
}

var logLevels = []string{"debug", "info", "warn", "error"}

// Each rule carries its own message. Messages state the allowed values only,
// never the rejected value. Zog's int and duration schemas give an issue with an
// empty message, so the numbers and the duration are checked as strings.
var schema = z.Struct(z.Shape{
	"LogLevel":           z.String().OneOf(logLevels, z.Message("must be one of "+strings.Join(logLevels, " "))).Default("info"),
	"HTTPPort":           wholeNumber("8080", 1, 65535, "must be a whole number from 1 to 65535"),
	"HTTPRequestTimeout": z.String().Default("10s").TestFunc(isPositiveDuration, z.Message("must be a positive duration with a unit, like 10s or 500ms")),
	"HTTPMaxBodyBytes":   wholeNumber("1048576", 1, math.MaxInt64, "must be a whole number of at least 1"),
	"HTTPMaxInFlight":    wholeNumber("100", 1, math.MaxInt, "must be a whole number of at least 1"),
})

// Load validates the variables that getenv returns. An unset or empty variable takes its default.
// Values are used as given: no trimming and no case folding.
func Load(getenv func(name string) string) (Config, error) {
	var raw rawConfig
	issues := schema.Parse(envProvider{getenv: getenv}, &raw)
	if len(issues) > 0 {
		return Config{}, invalidVariables(issues)
	}
	// The schema accepted every value, so these conversions cannot fail.
	port, _ := parseWholeNumber(raw.HTTPPort, 1, 65535)
	timeout, _ := time.ParseDuration(raw.HTTPRequestTimeout)
	maxBody, _ := parseWholeNumber(raw.HTTPMaxBodyBytes, 1, math.MaxInt64)
	maxInFlight, _ := parseWholeNumber(raw.HTTPMaxInFlight, 1, math.MaxInt)
	return Config{
		LogLevel:           raw.LogLevel,
		HTTPPort:           int(port),
		HTTPRequestTimeout: timeout,
		HTTPMaxBodyBytes:   maxBody,
		HTTPMaxInFlight:    int(maxInFlight),
	}, nil
}

func wholeNumber(defaultValue string, min, max int64, message string) *z.StringSchema[string] {
	return z.String().Default(defaultValue).TestFunc(func(value *string, _ z.Ctx) bool {
		_, ok := parseWholeNumber(*value, min, max)
		return ok
	}, z.Message(message))
}

// parseWholeNumber accepts decimal digits only (no sign, no spaces) with a value from min to max.
func parseWholeNumber(value string, min, max int64) (int64, bool) {
	if value == "" || strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, false
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return number, number >= min && number <= max
}

func isPositiveDuration(value *string, _ z.Ctx) bool {
	duration, err := time.ParseDuration(*value)
	return err == nil && duration > 0
}

// invalidVariables returns one error item per invalid variable.
func invalidVariables(issues z.ZogIssueList) error {
	items := make([]error, 0, len(issues))
	for _, issue := range issues {
		items = append(items, fmt.Errorf("%s: %s", issue.PathString(), issue.Message))
	}
	return errors.Join(items...)
}

// envProvider feeds the schema from getenv instead of the process environment.
// Zog's zenv provider reads os.Getenv and trims every value, so " info" would pass.
// This type depends on zog/pkgs/internals: recheck it on every Zog upgrade.
type envProvider struct {
	getenv func(name string) string
}

var _ p.DataProvider = envProvider{}

func (e envProvider) Get(name string) any {
	value := e.getenv(name)
	if value == "" {
		return nil
	}
	return value
}

func (e envProvider) GetByField(field reflect.StructField, _ string) (any, string) {
	name := field.Tag.Get("env")
	return e.Get(name), name
}

func (e envProvider) GetNestedProvider(string) p.DataProvider {
	return e
}

func (e envProvider) GetUnderlying() any {
	return nil
}
