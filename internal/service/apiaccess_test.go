package service_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// A key lives above 0 and at most 90 days (FR-6), given as a Go duration or as whole days.
func TestParseKeyTTLAcceptsADurationOrWholeDaysAboveZeroAndUpTo90Days(t *testing.T) {
	day := 24 * time.Hour
	tests := []struct {
		ttl  string
		want time.Duration
	}{
		{"", 90 * day},
		{"90d", 90 * day},
		{"2160h", 90 * day},
		{"1d", day},
		{"30m", 30 * time.Minute},
		{"1ns", time.Nanosecond},
	}
	for _, tt := range tests {
		t.Run(tt.ttl, func(t *testing.T) {
			got, err := service.ParseKeyTTL(tt.ttl)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseKeyTTLRefusesAnythingElseAsAValidationError(t *testing.T) {
	for _, ttl := range []string{
		"2160h1s", "91d", "0s", "0d", "-1h", "-1d", "1.5d", "abc", "d", "90", "99999999999999999d",
	} {
		t.Run(ttl, func(t *testing.T) {
			got, err := service.ParseKeyTTL(ttl)

			assert.ErrorIs(t, err, apperr.ErrValidation, "got %s", got)
		})
	}
}
