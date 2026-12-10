// Package config reads the process configuration from environment variables
// and validates it with one Zog schema.
package configs

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	z "github.com/Oudwins/zog"
	p "github.com/Oudwins/zog/pkgs/internals"
	"github.com/jackc/pgx/v5/pgconn"
)

// Config holds the validated settings.
type Config struct {
	LogLevel           string
	HTTPPort           int
	HTTPRequestTimeout time.Duration
	HTTPMaxBodyBytes   int64
	HTTPMaxInFlight    int
	ShutdownDrainDelay time.Duration
	// DatabaseURL holds the database password: never log it or put it in an error.
	DatabaseURL       string
	DBMaxConns        int32
	DBConnectTimeout  time.Duration
	DBMaxConnLifetime time.Duration
	DBMaxConnIdleTime time.Duration
	MetricsPort       int
	// OTLPEndpoint is where spans are exported over OTLP/HTTP; empty means no export.
	OTLPEndpoint string
	// AuthRefreshInterval is how often the api reloads the API keys from the database.
	AuthRefreshInterval time.Duration
	// AuthMaxSnapshotAge is the age of the loaded keys past which the api is not ready.
	AuthMaxSnapshotAge time.Duration
	// KafkaBrokers are the host:port addresses the worker reaches Kafka on.
	KafkaBrokers []string
	// KafkaTopicPartitions is the partition count the worker creates the status topic with. Fixed once the
	// topic exists: more partitions later would move cargo ids and break their order during the move.
	KafkaTopicPartitions int32
	// OutboxRetention is how long a published and audited outbox row is kept before the worker deletes it.
	OutboxRetention time.Duration
}

// rawConfig is what the schema parses: every variable as a string, so each rule
// can carry its own message. Each field names its variable in the env tag.
type rawConfig struct {
	LogLevel           string `env:"LOG_LEVEL"`
	HTTPPort           string `env:"HTTP_PORT"`
	HTTPRequestTimeout string `env:"HTTP_REQUEST_TIMEOUT"`
	HTTPMaxBodyBytes   string `env:"HTTP_MAX_BODY_BYTES"`
	HTTPMaxInFlight    string `env:"HTTP_MAX_IN_FLIGHT"`
	ShutdownDrainDelay string `env:"SHUTDOWN_DRAIN_DELAY"`
	DatabaseURL        string `env:"DATABASE_URL"`
	DBMaxConns         string `env:"DB_MAX_CONNS"`
	DBConnectTimeout   string `env:"DB_CONNECT_TIMEOUT"`
	DBMaxConnLifetime  string `env:"DB_MAX_CONN_LIFETIME"`
	DBMaxConnIdleTime  string `env:"DB_MAX_CONN_IDLE_TIME"`
	MetricsPort        string `env:"METRICS_PORT"`
	OTLPEndpoint       string `env:"OTEL_EXPORTER_OTLP_ENDPOINT"`

	AuthRefreshInterval string `env:"AUTH_REFRESH_INTERVAL"`
	AuthMaxSnapshotAge  string `env:"AUTH_MAX_SNAPSHOT_AGE"`

	KafkaBrokers         string `env:"KAFKA_BROKERS"`
	KafkaTopicPartitions string `env:"KAFKA_TOPIC_PARTITIONS"`
	OutboxRetention      string `env:"OUTBOX_RETENTION"`
}

var logLevels = []string{"debug", "info", "warn", "error"}

var joinedLogLevels = strings.Join(logLevels, " ")

// wholeRange is the range of a whole-number variable, both ends included. The schema checks a
// value against it and Load converts the value with it, so each range is written once.
type wholeRange struct{ lo, hi int64 }

var (
	portRange        = wholeRange{lo: 1, hi: 65535}
	maxBodyRange     = wholeRange{lo: 1, hi: math.MaxInt64}
	maxInFlightRange = wholeRange{lo: 1, hi: math.MaxInt}
	maxConnsRange    = wholeRange{lo: 1, hi: math.MaxInt32}
	partitionsRange  = wholeRange{lo: 1, hi: 10000}
)

const kafkaBrokersMessage = "must be one or more host:port addresses separated by commas, like kafka:9092"

var postgresURLPrefixes = []string{"postgres://", "postgresql://"}

const databaseURLMessage = "must be set to a postgres:// or postgresql:// URL"

var otlpEndpointSchemes = []string{"http", "https"}

// Each rule carries its own message. Messages state the allowed values only,
// never the rejected value. Zog's int and duration schemas give an issue with an
// empty message, so the numbers and the duration are checked as strings.
var schema = z.Struct(z.Shape{
	"LogLevel":           z.String().OneOf(logLevels, z.Message("must be one of "+joinedLogLevels)).Default("info"),
	"HTTPPort":           wholeNumberSchema("8080", portRange, "must be a whole number from 1 to 65535"),
	"HTTPRequestTimeout": z.String().Default("10s").TestFunc(isPositiveDuration, z.Message("must be a positive duration with a unit, like 10s or 500ms")),
	"HTTPMaxBodyBytes":   wholeNumberSchema("1048576", maxBodyRange, "must be a whole number of at least 1"),
	"HTTPMaxInFlight":    wholeNumberSchema("20", maxInFlightRange, "must be a whole number of at least 1"),
	"ShutdownDrainDelay": z.String().Default("0s").TestFunc(isZeroOrPositiveDuration, z.Message("must be a zero or positive duration with a unit, like 3s or 500ms")),
	"DatabaseURL":        z.String().Required(z.Message(databaseURLMessage)).TestFunc(isPostgresURL, z.Message(databaseURLMessage)),
	"DBMaxConns":         wholeNumberSchema("20", maxConnsRange, "must be a whole number from 1 to 2147483647"),
	"DBConnectTimeout":   positiveDurationSchema("5s"),
	"DBMaxConnLifetime":  positiveDurationSchema("1h"),
	"DBMaxConnIdleTime":  positiveDurationSchema("30m"),
	"MetricsPort":        wholeNumberSchema("9464", portRange, "must be a whole number from 1 to 65535"),
	"OTLPEndpoint":       z.String().TestFunc(isEmptyOrHTTPURL, z.Message("must be empty or an http:// or https:// URL with a host")),

	"AuthRefreshInterval": positiveDurationSchema("10s"),
	"AuthMaxSnapshotAge":  positiveDurationSchema("5m"),

	"KafkaBrokers":         z.String().Default("127.0.0.1:9092").TestFunc(isBrokerList, z.Message(kafkaBrokersMessage)),
	"KafkaTopicPartitions": wholeNumberSchema("6", partitionsRange, "must be a whole number from 1 to 10000"),
	"OutboxRetention":      positiveDurationSchema("168h"),
})

// Load validates the variables that getenv returns. An unset or empty variable takes its default.
// Values are used as given: no trimming and no case folding.
func Load(getenv func(name string) string) (Config, error) {
	var raw rawConfig
	issues := schema.Parse(envProvider{getenv: getenv}, &raw)
	if len(issues) > 0 {
		return Config{}, invalidVariables(issues)
	}
	cfg, err := convert(raw)
	if err != nil {
		return Config{}, err
	}
	// Each request in flight may hold one connection, so more requests than connections would queue for one.
	if cfg.HTTPMaxInFlight > int(cfg.DBMaxConns) {
		return Config{}, errors.New("HTTP_MAX_IN_FLIGHT: must be at most DB_MAX_CONNS")
	}
	// A reload starts at a tick and may take up to one interval before it is cut, so between two good
	// reloads the snapshot ages up to two intervals; a third keeps a slow but healthy database from
	// flapping readiness. Divided rather than multiplied, so a huge interval cannot overflow.
	if cfg.AuthMaxSnapshotAge/3 < cfg.AuthRefreshInterval {
		return Config{}, errors.New("AUTH_MAX_SNAPSHOT_AGE: must be at least 3 times AUTH_REFRESH_INTERVAL")
	}
	return cfg, nil
}

// convert turns the validated strings into their typed values. The schema accepted every value, so a
// failure here means the schema and the conversion disagree: it is returned and never ignored.
func convert(raw rawConfig) (Config, error) {
	port, portErr := convertWholeNumber("HTTP_PORT", raw.HTTPPort, portRange)
	timeout, timeoutErr := time.ParseDuration(raw.HTTPRequestTimeout)
	maxBody, maxBodyErr := convertWholeNumber("HTTP_MAX_BODY_BYTES", raw.HTTPMaxBodyBytes, maxBodyRange)
	maxInFlight, maxInFlightErr := convertWholeNumber("HTTP_MAX_IN_FLIGHT", raw.HTTPMaxInFlight, maxInFlightRange)
	drainDelay, drainDelayErr := time.ParseDuration(raw.ShutdownDrainDelay)
	maxConns, maxConnsErr := convertWholeNumber("DB_MAX_CONNS", raw.DBMaxConns, maxConnsRange)
	connectTimeout, connectTimeoutErr := time.ParseDuration(raw.DBConnectTimeout)
	lifetime, lifetimeErr := time.ParseDuration(raw.DBMaxConnLifetime)
	idleTime, idleTimeErr := time.ParseDuration(raw.DBMaxConnIdleTime)
	metricsPort, metricsPortErr := convertWholeNumber("METRICS_PORT", raw.MetricsPort, portRange)
	refreshInterval, refreshIntervalErr := time.ParseDuration(raw.AuthRefreshInterval)
	maxSnapshotAge, maxSnapshotAgeErr := time.ParseDuration(raw.AuthMaxSnapshotAge)
	partitions, partitionsErr := convertWholeNumber("KAFKA_TOPIC_PARTITIONS", raw.KafkaTopicPartitions, partitionsRange)
	retention, retentionErr := time.ParseDuration(raw.OutboxRetention)
	err := errors.Join(portErr, timeoutErr, maxBodyErr, maxInFlightErr, drainDelayErr, maxConnsErr, connectTimeoutErr, lifetimeErr, idleTimeErr, metricsPortErr,
		refreshIntervalErr, maxSnapshotAgeErr, partitionsErr, retentionErr)
	if err != nil {
		return Config{}, fmt.Errorf("convert validated variables: %w", err)
	}
	return Config{
		LogLevel:           raw.LogLevel,
		HTTPPort:           int(port),
		HTTPRequestTimeout: timeout,
		HTTPMaxBodyBytes:   maxBody,
		HTTPMaxInFlight:    int(maxInFlight),
		ShutdownDrainDelay: drainDelay,
		DatabaseURL:        raw.DatabaseURL,
		DBMaxConns:         int32(maxConns),
		DBConnectTimeout:   connectTimeout,
		DBMaxConnLifetime:  lifetime,
		DBMaxConnIdleTime:  idleTime,
		MetricsPort:        int(metricsPort),
		OTLPEndpoint:       raw.OTLPEndpoint,

		AuthRefreshInterval: refreshInterval,
		AuthMaxSnapshotAge:  maxSnapshotAge,

		KafkaBrokers:         strings.Split(raw.KafkaBrokers, ","),
		KafkaTopicPartitions: int32(partitions),
		OutboxRetention:      retention,
	}, nil
}

func convertWholeNumber(name, value string, r wholeRange) (int64, error) {
	number, ok := parseWholeNumber(value, r)
	if !ok {
		return 0, fmt.Errorf("%s: not a whole number from %d to %d", name, r.lo, r.hi)
	}
	return number, nil
}

func wholeNumberSchema(defaultValue string, r wholeRange, message string) *z.StringSchema[string] {
	return z.String().Default(defaultValue).TestFunc(func(value *string, _ z.Ctx) bool {
		_, ok := parseWholeNumber(*value, r)
		return ok
	}, z.Message(message))
}

// parseWholeNumber accepts decimal digits only (no sign, no spaces) with a value inside r.
func parseWholeNumber(value string, r wholeRange) (int64, bool) {
	if value == "" || strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, false
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return number, number >= r.lo && number <= r.hi
}

func positiveDurationSchema(defaultValue string) *z.StringSchema[string] {
	return z.String().Default(defaultValue).TestFunc(isPositiveDuration, z.Message("must be a positive duration with a unit, like "+defaultValue+" or 500ms"))
}

// isPostgresURL accepts only the URL form: golang-migrate cannot use pgx's keyword form (host=h user=u).
func isPostgresURL(value *string, _ z.Ctx) bool {
	isURLForm := slices.ContainsFunc(postgresURLPrefixes, func(prefix string) bool { return strings.HasPrefix(*value, prefix) })
	if !isURLForm {
		return false
	}
	// The parse error quotes the URL with its password, so only its absence is used.
	_, err := pgconn.ParseConfig(*value)
	return err == nil
}

// isEmptyOrHTTPURL accepts no endpoint, or an http or https URL that names a host.
func isEmptyOrHTTPURL(value *string, _ z.Ctx) bool {
	if *value == "" {
		return true
	}
	// The parse error quotes the value, so only its absence is used.
	endpoint, err := url.Parse(*value)
	if err != nil {
		return false
	}
	return slices.Contains(otlpEndpointSchemes, endpoint.Scheme) && endpoint.Hostname() != ""
}

// isBrokerList accepts host:port items separated by commas, each with a host and a port from 1 to 65535.
func isBrokerList(value *string, _ z.Ctx) bool {
	for broker := range strings.SplitSeq(*value, ",") {
		host, port, err := net.SplitHostPort(broker)
		if err != nil || host == "" {
			return false
		}
		if _, ok := parseWholeNumber(port, portRange); !ok {
			return false
		}
	}
	return true
}

func isPositiveDuration(value *string, _ z.Ctx) bool {
	duration, err := time.ParseDuration(*value)
	return err == nil && duration > 0
}

func isZeroOrPositiveDuration(value *string, _ z.Ctx) bool {
	duration, err := time.ParseDuration(*value)
	return err == nil && duration >= 0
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
