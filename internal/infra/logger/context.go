package logger

import (
	"context"

	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

type contextKey struct{}

// WithContext returns a child context that carries l.
func WithContext(ctx context.Context, l *zap.Logger) context.Context {
	return context.WithValue(ctx, contextKey{}, l)
}

// FromContext returns the logger ctx carries, or the base logger when it carries none.
// When ctx holds a valid span context, the returned logger adds its trace_id and span_id
// to every line; they are read now, not when the logger was stored.
func FromContext(ctx context.Context) *zap.Logger {
	l := stored(ctx)
	span := trace.SpanContextFromContext(ctx)
	if !span.IsValid() {
		return l
	}
	return l.With(
		zap.String("trace_id", span.TraceID().String()),
		zap.String("span_id", span.SpanID().String()),
	)
}

// With returns a child context whose logger adds fields to every later line.
// The logger of ctx does not change.
func With(ctx context.Context, fields ...zap.Field) context.Context {
	return WithContext(ctx, stored(ctx).With(fields...))
}

func RequestID(id string) zap.Field {
	return zap.String("request_id", id)
}

func Client(name string) zap.Field {
	return zap.String("client", name)
}

func Role(role string) zap.Field {
	return zap.String("role", role)
}

func KeyID(id string) zap.Field {
	return zap.String("key_id", id)
}

// stored returns the logger without the span ids, so With does not bake them in.
func stored(ctx context.Context) *zap.Logger {
	l, _ := ctx.Value(contextKey{}).(*zap.Logger)
	if l == nil {
		return base
	}
	return l
}
