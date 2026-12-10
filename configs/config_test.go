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

const testDatabaseURL = "postgres://gofloat:gofloat@127.0.0.1:5432/gofloat?sslmode=disable"

// fromMap reads env, with DATABASE_URL set to testDatabaseURL unless env names it.
func fromMap(env map[string]string) func(string) string {
	return func(name string) string {
		value, isSet := env[name]
		if !isSet && name == "DATABASE_URL" {
			return testDatabaseURL
		}
		return value
	}
}

// defaults is the config an env holding only DATABASE_URL loads.
var defaults = Config{
	LogLevel: "info", HTTPPort: 8080, HTTPRequestTimeout: 10 * time.Second, HTTPMaxBodyBytes: 1048576, HTTPMaxInFlight: 20,
	DatabaseURL: testDatabaseURL, DBMaxConns: 20, DBConnectTimeout: 5 * time.Second, DBMaxConnLifetime: time.Hour, DBMaxConnIdleTime: 30 * time.Minute,
	MetricsPort: 9464, AuthRefreshInterval: 10 * time.Second, AuthMaxSnapshotAge: 5 * time.Minute,
	KafkaBrokers: []string{"127.0.0.1:9092"}, KafkaTopicPartitions: 6, OutboxRetention: 168 * time.Hour,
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(fromMap(map[string]string{tt.variable: tt.value}))

			assert.EqualError(t, err, tt.want)
		})
	}
}

func TestLoadReadsTheDatabaseSettings(t *testing.T) {
	tests := []struct {
		name   string
		env    map[string]string
		change func(*Config) // what differs from the defaults; nil when nothing does
	}{
		{"only DATABASE_URL set", map[string]string{}, nil},
		{"empty values take the defaults", map[string]string{"DB_MAX_CONNS": "", "DB_CONNECT_TIMEOUT": "", "DB_MAX_CONN_LIFETIME": "", "DB_MAX_CONN_IDLE_TIME": ""}, nil},
		{"postgresql scheme", map[string]string{"DATABASE_URL": "postgresql://u:pw@db:6543/app"}, func(c *Config) { c.DatabaseURL = "postgresql://u:pw@db:6543/app" }},
		{"pool size", map[string]string{"DB_MAX_CONNS": "50"}, func(c *Config) { c.DBMaxConns = 50 }},
		{"largest int32 pool size", map[string]string{"DB_MAX_CONNS": "2147483647"}, func(c *Config) { c.DBMaxConns = math.MaxInt32 }},
		{"connect timeout", map[string]string{"DB_CONNECT_TIMEOUT": "250ms"}, func(c *Config) { c.DBConnectTimeout = 250 * time.Millisecond }},
		{"connection lifetime", map[string]string{"DB_MAX_CONN_LIFETIME": "2h"}, func(c *Config) { c.DBMaxConnLifetime = 2 * time.Hour }},
		{"connection idle time", map[string]string{"DB_MAX_CONN_IDLE_TIME": "90s"}, func(c *Config) { c.DBMaxConnIdleTime = 90 * time.Second }},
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

// pgx's parse error quotes the URL with its password, so the whole message is compared.
func TestLoadRejectsAMissingOrInvalidDatabaseURLWithoutEchoingIt(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{"unset", map[string]string{}},
		{"empty", map[string]string{"DATABASE_URL": ""}},
		{"another scheme", map[string]string{"DATABASE_URL": "mysql://u:s3cr3t-pw@h/db"}},
		{"port that is not a number", map[string]string{"DATABASE_URL": "postgres://u:s3cr3t-pw@h:notaport/db"}},
		{"keyword form", map[string]string{"DATABASE_URL": "host=h user=u"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(func(name string) string { return tt.env[name] })

			assert.EqualError(t, err, "DATABASE_URL: must be set to a postgres:// or postgresql:// URL")
		})
	}
}

func TestLoadRejectsAnInvalidDatabaseSettingWithOneItemAndWithoutEchoingIt(t *testing.T) {
	const maxConnsMessage = "DB_MAX_CONNS: must be a whole number from 1 to 2147483647"
	tests := []struct {
		name, variable, value, want string
	}{
		{"pool size 0", "DB_MAX_CONNS", "0", maxConnsMessage},
		{"pool size negative", "DB_MAX_CONNS", "-1", maxConnsMessage},
		{"pool size text", "DB_MAX_CONNS", "abc", maxConnsMessage},
		{"pool size above int32", "DB_MAX_CONNS", "2147483648", maxConnsMessage},
		{"connect timeout 0s", "DB_CONNECT_TIMEOUT", "0s", "DB_CONNECT_TIMEOUT: must be a positive duration with a unit, like 5s or 500ms"},
		{"connect timeout without a unit", "DB_CONNECT_TIMEOUT", "5", "DB_CONNECT_TIMEOUT: must be a positive duration with a unit, like 5s or 500ms"},
		{"lifetime text", "DB_MAX_CONN_LIFETIME", "abc", "DB_MAX_CONN_LIFETIME: must be a positive duration with a unit, like 1h or 500ms"},
		{"lifetime 0s", "DB_MAX_CONN_LIFETIME", "0s", "DB_MAX_CONN_LIFETIME: must be a positive duration with a unit, like 1h or 500ms"},
		{"idle time negative", "DB_MAX_CONN_IDLE_TIME", "-1m", "DB_MAX_CONN_IDLE_TIME: must be a positive duration with a unit, like 30m or 500ms"},
		{"idle time without a unit", "DB_MAX_CONN_IDLE_TIME", "30", "DB_MAX_CONN_IDLE_TIME: must be a positive duration with a unit, like 30m or 500ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(fromMap(map[string]string{tt.variable: tt.value}))

			assert.EqualError(t, err, tt.want)
		})
	}
}

// The whole message is compared on a rejected value, so the value cannot appear in it.
func TestLoadReadsTheTelemetrySettings(t *testing.T) {
	const portMessage = "METRICS_PORT: must be a whole number from 1 to 65535"
	const endpointMessage = "OTEL_EXPORTER_OTLP_ENDPOINT: must be empty or an http:// or https:// URL with a host"
	tests := []struct {
		name    string
		env     map[string]string
		change  func(*Config) // what differs from the defaults; nil when nothing does
		wantErr string
	}{
		{"unset gives port 9464 and no endpoint", map[string]string{}, nil, ""},
		{"empty values take the defaults", map[string]string{"METRICS_PORT": "", "OTEL_EXPORTER_OTLP_ENDPOINT": ""}, nil, ""},
		{"lowest port", map[string]string{"METRICS_PORT": "1"}, func(c *Config) { c.MetricsPort = 1 }, ""},
		{"highest port", map[string]string{"METRICS_PORT": "65535"}, func(c *Config) { c.MetricsPort = 65535 }, ""},
		{"http endpoint with a port", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://jaeger:4318"}, func(c *Config) { c.OTLPEndpoint = "http://jaeger:4318" }, ""},
		{"https endpoint", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://otel.example"}, func(c *Config) { c.OTLPEndpoint = "https://otel.example" }, ""},
		{"port 0", map[string]string{"METRICS_PORT": "0"}, nil, portMessage},
		{"port 65536", map[string]string{"METRICS_PORT": "65536"}, nil, portMessage},
		{"port with text after it", map[string]string{"METRICS_PORT": "9464x"}, nil, portMessage},
		{"endpoint with no scheme", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "jaeger:4318"}, nil, endpointMessage},
		{"endpoint with another scheme", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "ftp://jaeger:4318"}, nil, endpointMessage},
		{"endpoint with no host", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://"}, nil, endpointMessage},
		{"endpoint with a port and no host", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://:4318"}, nil, endpointMessage},
		{"endpoint that does not parse", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://s3cr3t host"}, nil, endpointMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(fromMap(tt.env))

			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			want := defaults
			if tt.change != nil {
				tt.change(&want)
			}
			require.NoError(t, err)
			assert.Equal(t, want, cfg)
		})
	}
}

// Each request in flight may hold a connection, so the in-flight limit may not exceed the pool size.
func TestLoadRejectsAnInFlightLimitAboveThePoolSize(t *testing.T) {
	const crossCheckMessage = "HTTP_MAX_IN_FLIGHT: must be at most DB_MAX_CONNS"
	tests := []struct {
		name         string
		env          map[string]string
		wantInFlight int
		wantMaxConns int32
		wantErr      string
	}{
		{"both unset", map[string]string{}, 20, 20, ""},
		{"equal", map[string]string{"HTTP_MAX_IN_FLIGHT": "20", "DB_MAX_CONNS": "20"}, 20, 20, ""},
		{"one above the pool", map[string]string{"HTTP_MAX_IN_FLIGHT": "21", "DB_MAX_CONNS": "20"}, 0, 0, crossCheckMessage},
		{"pool below the in-flight default", map[string]string{"DB_MAX_CONNS": "10"}, 0, 0, crossCheckMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(fromMap(tt.env))

			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantInFlight, cfg.HTTPMaxInFlight)
			assert.Equal(t, tt.wantMaxConns, cfg.DBMaxConns)
		})
	}
}

// A snapshot ages up to two refresh intervals between good refreshes, so the max age must be at
// least three.
func TestLoadReadsTheAuthSettings(t *testing.T) {
	const intervalMessage = "AUTH_REFRESH_INTERVAL: must be a positive duration with a unit, like 10s or 500ms"
	const maxAgeMessage = "AUTH_MAX_SNAPSHOT_AGE: must be a positive duration with a unit, like 5m or 500ms"
	const crossCheckMessage = "AUTH_MAX_SNAPSHOT_AGE: must be at least 3 times AUTH_REFRESH_INTERVAL"
	tests := []struct {
		name    string
		env     map[string]string
		change  func(*Config) // what differs from the defaults; nil when nothing does
		wantErr string
	}{
		{"unset gives 10s and 5m", map[string]string{}, nil, ""},
		{"empty values take the defaults", map[string]string{"AUTH_REFRESH_INTERVAL": "", "AUTH_MAX_SNAPSHOT_AGE": ""}, nil, ""},
		{"max age exactly three intervals", map[string]string{"AUTH_REFRESH_INTERVAL": "10s", "AUTH_MAX_SNAPSHOT_AGE": "30s"},
			func(c *Config) {
				c.AuthRefreshInterval, c.AuthMaxSnapshotAge = 10*time.Second, 30*time.Second
			}, ""},
		{"max age one nanosecond under three intervals", map[string]string{"AUTH_REFRESH_INTERVAL": "10s", "AUTH_MAX_SNAPSHOT_AGE": "29.999999999s"}, nil, crossCheckMessage},
		{"interval 0s", map[string]string{"AUTH_REFRESH_INTERVAL": "0s"}, nil, intervalMessage},
		{"interval without a unit", map[string]string{"AUTH_REFRESH_INTERVAL": "10"}, nil, intervalMessage},
		{"interval negative", map[string]string{"AUTH_REFRESH_INTERVAL": "-1s"}, nil, intervalMessage},
		{"max age 0s", map[string]string{"AUTH_MAX_SNAPSHOT_AGE": "0s"}, nil, maxAgeMessage},
		{"max age without a unit", map[string]string{"AUTH_MAX_SNAPSHOT_AGE": "10"}, nil, maxAgeMessage},
		{"max age equal to the interval", map[string]string{"AUTH_REFRESH_INTERVAL": "30s", "AUTH_MAX_SNAPSHOT_AGE": "30s"}, nil, crossCheckMessage},
		{"interval over a third of the default max age", map[string]string{"AUTH_REFRESH_INTERVAL": "100.001s"}, nil, crossCheckMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(fromMap(tt.env))

			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			want := defaults
			if tt.change != nil {
				tt.change(&want)
			}
			require.NoError(t, err)
			assert.Equal(t, want, cfg)
		})
	}
}

func TestLoadReadsTheEventSettings(t *testing.T) {
	const brokersMessage = "KAFKA_BROKERS: " + kafkaBrokersMessage
	const partitionsMessage = "KAFKA_TOPIC_PARTITIONS: must be a whole number from 1 to 10000"
	const retentionMessage = "OUTBOX_RETENTION: must be a positive duration with a unit, like 168h or 500ms"
	tests := []struct {
		name    string
		env     map[string]string
		change  func(*Config)
		wantErr string
	}{
		{"unset gives one local broker, 6 partitions and 7 days", map[string]string{}, nil, ""},
		{"two brokers", map[string]string{"KAFKA_BROKERS": "kafka-1:9092,kafka-2:9093"},
			func(c *Config) { c.KafkaBrokers = []string{"kafka-1:9092", "kafka-2:9093"} }, ""},
		{"partitions and retention", map[string]string{"KAFKA_TOPIC_PARTITIONS": "12", "OUTBOX_RETENTION": "48h"},
			func(c *Config) { c.KafkaTopicPartitions, c.OutboxRetention = 12, 48*time.Hour }, ""},
		{"a broker without a port", map[string]string{"KAFKA_BROKERS": "kafka"}, nil, brokersMessage},
		{"a broker without a host", map[string]string{"KAFKA_BROKERS": ":9092"}, nil, brokersMessage},
		{"an empty item", map[string]string{"KAFKA_BROKERS": "kafka:9092,"}, nil, brokersMessage},
		{"a port out of range", map[string]string{"KAFKA_BROKERS": "kafka:65536"}, nil, brokersMessage},
		{"0 partitions", map[string]string{"KAFKA_TOPIC_PARTITIONS": "0"}, nil, partitionsMessage},
		{"too many partitions", map[string]string{"KAFKA_TOPIC_PARTITIONS": "10001"}, nil, partitionsMessage},
		{"retention without a unit", map[string]string{"OUTBOX_RETENTION": "7"}, nil, retentionMessage},
		{"retention 0s", map[string]string{"OUTBOX_RETENTION": "0s"}, nil, retentionMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(fromMap(tt.env))

			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			want := defaults
			if tt.change != nil {
				tt.change(&want)
			}
			require.NoError(t, err)
			assert.Equal(t, want, cfg)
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
	valid := rawConfig{
		LogLevel: "info", HTTPPort: "8080", HTTPRequestTimeout: "10s", HTTPMaxBodyBytes: "1048576", HTTPMaxInFlight: "20", ShutdownDrainDelay: "3s",
		DatabaseURL: testDatabaseURL, DBMaxConns: "20", DBConnectTimeout: "5s", DBMaxConnLifetime: "1h", DBMaxConnIdleTime: "30m",
		MetricsPort: "9464", AuthRefreshInterval: "10s", AuthMaxSnapshotAge: "5m",
		KafkaBrokers: "127.0.0.1:9092", KafkaTopicPartitions: "6", OutboxRetention: "168h",
	}
	tests := []struct {
		name   string
		change func(*rawConfig)
		want   string
	}{
		{"port out of range", func(r *rawConfig) { r.HTTPPort = "65536" }, "HTTP_PORT"},
		{"body limit of 0", func(r *rawConfig) { r.HTTPMaxBodyBytes = "0" }, "HTTP_MAX_BODY_BYTES"},
		{"in-flight limit that is not a number", func(r *rawConfig) { r.HTTPMaxInFlight = "many" }, "HTTP_MAX_IN_FLIGHT"},
		{"pool size above int32", func(r *rawConfig) { r.DBMaxConns = "2147483648" }, "DB_MAX_CONNS"},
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
	getenv := fromMap(map[string]string{})
	_, err := Load(func(name string) string {
		read = append(read, name)
		return getenv(name)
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
