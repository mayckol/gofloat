package service_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestListLogisticsSitesChecksReadPermissionBeforeValidatingOptions(t *testing.T) {
	sites := service.NewLogisticsSites(nil, nil, nil, time.Now)
	_, err := sites.List(t.Context(), entity.Principal{}, service.LogisticsSiteListOptions{Limit: 101})
	require.ErrorIs(t, err, apperr.ErrForbidden)
}
