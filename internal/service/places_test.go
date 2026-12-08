package service_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestListPlacesChecksReadPermissionBeforeValidatingOptions(t *testing.T) {
	places := service.NewPlaces(nil, nil, nil, time.Now)
	_, err := places.List(t.Context(), entity.Principal{}, service.PlaceListOptions{Limit: 101})
	require.ErrorIs(t, err, apperr.ErrForbidden)
}
