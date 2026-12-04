package logger

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func newTestLogger(t *testing.T) (*bytes.Buffer, context.Context) {
	t.Helper()
	var out bytes.Buffer
	l, err := build("debug", &out)
	require.NoError(t, err)
	return &out, WithContext(context.Background(), l)
}

func withSpan(t *testing.T, ctx context.Context, traceID, spanID string) context.Context {
	t.Helper()
	tid, err := trace.TraceIDFromHex(traceID)
	require.NoError(t, err)
	sid, err := trace.SpanIDFromHex(spanID)
	require.NoError(t, err)
	return trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.FlagsSampled,
	}))
}

func TestFromContextWithoutALoggerWritesToTheBaseLogger(t *testing.T) {
	var out bytes.Buffer
	l, err := build("info", &out)
	require.NoError(t, err)
	useBase(t, l)

	FromContext(context.Background()).Info("from the base")

	lines := parseLines(t, &out)
	require.Len(t, lines, 1)
	assert.Equal(t, "from the base", lines[0]["msg"])
}

func TestWithAddsRequestFieldsToEveryChildLineAndLeavesTheParentAlone(t *testing.T) {
	out, parent := newTestLogger(t)

	child := With(parent, RequestID("req-1"), Client("acme"), Role("operator"), KeyID("k-42"))
	FromContext(child).Info("first")
	FromContext(child).Warn("second")
	FromContext(parent).Info("parent")

	lines := parseLines(t, out)
	require.Len(t, lines, 3)
	for _, line := range lines[:2] {
		assert.Equal(t, "req-1", line["request_id"])
		assert.Equal(t, "acme", line["client"])
		assert.Equal(t, "operator", line["role"])
		assert.Equal(t, "k-42", line["key_id"])
	}
	for _, key := range []string{"request_id", "client", "role", "key_id"} {
		assert.NotContains(t, lines[2], key, "the parent line must not carry %s", key)
	}
}

func TestFromContextAddsTheSpanIdsOfTheContextItIsGiven(t *testing.T) {
	out, ctx := newTestLogger(t) // the logger is stored before any span exists
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const spanID = "00f067aa0ba902b7"

	FromContext(withSpan(t, ctx, traceID, spanID)).Info("traced")
	FromContext(ctx).Info("untraced")

	lines := parseLines(t, out)
	require.Len(t, lines, 2)
	assert.Equal(t, traceID, lines[0]["trace_id"])
	assert.Equal(t, spanID, lines[0]["span_id"])
	assert.NotContains(t, lines[1], "trace_id")
	assert.NotContains(t, lines[1], "span_id")
}

func TestWithDoesNotFreezeTheSpanIdsOfItsContext(t *testing.T) {
	out, ctx := newTestLogger(t)
	first := withSpan(t, ctx, "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7")
	child := With(first, RequestID("req-1"))
	second := withSpan(t, child, "0af7651916cd43dd8448eb211c80319c", "b9c7c989f97918e1")

	FromContext(second).Info("second span")

	raw := strings.TrimSpace(out.String())
	assert.Equal(t, 1, strings.Count(raw, `"trace_id"`), "trace_id must appear once: %s", raw)
	lines := parseLines(t, out)
	require.Len(t, lines, 1)
	assert.Equal(t, "0af7651916cd43dd8448eb211c80319c", lines[0]["trace_id"])
	assert.Equal(t, "b9c7c989f97918e1", lines[0]["span_id"])
	assert.Equal(t, "req-1", lines[0]["request_id"])
}
