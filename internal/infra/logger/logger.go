// Package logger builds the zap JSON logger and carries request-scoped loggers in a context.
package logger

import (
	"fmt"
	"io"
	"os"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// base is what FromContext returns for a context that carries no logger.
// It writes info lines to stdout until New replaces it.
var base = zap.New(NewCore(zapcore.InfoLevel, os.Stdout))

// New builds the JSON logger for level, which writes to stdout, and makes it the base logger.
func New(level string) (*zap.Logger, error) {
	l, err := build(level, os.Stdout)
	if err != nil {
		return nil, err
	}
	base = l
	return l, nil
}

// NewStderr builds the JSON logger for startup failures, which happen before the configured
// logger exists. It writes error lines to stderr and leaves the base logger alone.
func NewStderr() *zap.Logger {
	return zap.New(NewCore(zapcore.ErrorLevel, os.Stderr))
}

func build(level string, out io.Writer) (*zap.Logger, error) {
	parsed, err := zapcore.ParseLevel(level)
	if err != nil {
		return nil, fmt.Errorf("parse log level: %w", err)
	}
	return zap.New(NewCore(parsed, out)), nil
}

// NewCore encodes log entries in the application JSON format and writes them to out.
func NewCore(level zapcore.LevelEnabler, out io.Writer) zapcore.Core {
	encoder := zapcore.NewJSONEncoder(zapcore.EncoderConfig{
		TimeKey:     "ts",
		LevelKey:    "level",
		MessageKey:  "msg",
		EncodeLevel: zapcore.LowercaseLevelEncoder,
		EncodeTime:  utcTime,
	})
	return zapcore.NewCore(encoder, zapcore.AddSync(out), level)
}

func utcTime(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
	enc.AppendString(t.UTC().Format(time.RFC3339Nano))
}
