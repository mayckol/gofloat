// Package config reads the process configuration from environment variables
// and validates it with one Zog schema.
package configs

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	z "github.com/Oudwins/zog"
	p "github.com/Oudwins/zog/pkgs/internals"
)

// Config holds the validated settings. Each field names its variable in the env tag.
type Config struct {
	LogLevel string `env:"LOG_LEVEL"`
}

var logLevels = []string{"debug", "info", "warn", "error"}

// Each rule carries its own message. Messages state the allowed values only,
// never the rejected value.
var schema = z.Struct(z.Shape{
	"LogLevel": z.String().OneOf(logLevels, z.Message("must be one of "+strings.Join(logLevels, " "))).Default("info"),
})

// Load validates the variables that getenv returns. An unset or empty variable takes its default.
// Values are used as given: no trimming and no case folding.
func Load(getenv func(name string) string) (Config, error) {
	var cfg Config
	issues := schema.Parse(envProvider{getenv: getenv}, &cfg)
	if len(issues) > 0 {
		return Config{}, invalidVariables(issues)
	}
	return cfg, nil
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
