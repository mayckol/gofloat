package apperr_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestErrorTextStartsWithTheCodeOnlyWhenThereIsOne(t *testing.T) {
	tests := []struct {
		name string
		err  *apperr.Error
		want string
	}{
		{"with a code", &apperr.Error{Kind: apperr.ErrConflict, Code: "cargo.invalid_transition", Detail: "The cargo is already delivered."}, "cargo.invalid_transition: The cargo is already delivered."},
		{"without a code", &apperr.Error{Kind: apperr.ErrConflict, Detail: "The cargo is already delivered."}, "The cargo is already delivered."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.err.Error())
		})
	}
}

func TestErrorsIsFindsTheKindOfAnErrorThatWasWrapped(t *testing.T) {
	err := fmt.Errorf("move cargo: %w", &apperr.Error{Kind: apperr.ErrConflict, Code: "cargo.invalid_transition", Detail: "No."})

	assert.ErrorIs(t, err, apperr.ErrConflict)
	assert.NotErrorIs(t, err, apperr.ErrNotFound)
}

func TestErrorsAsFindsTheErrorThroughAWrap(t *testing.T) {
	inner := &apperr.Error{Kind: apperr.ErrNotFound, Code: "vessel.not_found", Detail: "No such vessel."}
	err := fmt.Errorf("load vessel: %w", inner)

	var found *apperr.Error
	require.ErrorAs(t, err, &found)
	assert.Same(t, inner, found)
}
