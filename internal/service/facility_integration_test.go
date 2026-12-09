//go:build integration

package service_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// The lookup later waves use for location.facility_code: a facility the caller may not see is as
// unknown as a missing one, and a deactivated one is refused.
func TestLookupRefusesAnUnknownAHiddenAndADeactivatedFacility(t *testing.T) {
	pool, _ := testdb.New(t)
	access := service.NewAPIAccess(repository.NewAPIAccessRepository(pool))
	clientA, err := access.CreateClient(t.Context(), "acme", "viewer")
	require.NoError(t, err)
	clientB, err := access.CreateClient(t.Context(), "globex", "viewer")
	require.NoError(t, err)
	callerA := entity.Principal{ID: clientA.ID, Role: entity.RoleViewer}
	callerB := entity.Principal{ID: clientB.ID, Role: entity.RoleViewer}
	admin := entity.Principal{ID: clientA.ID, Role: entity.RoleFleetAdmin}
	facilities := service.NewFacilities(repository.NewFacilityRepository(pool), database.NewTxManager(pool), time.Now)
	warehouse, err := facilities.Create(t.Context(), admin, entity.Facility{
		Code: "ACME-WH01", Name: "Acme Warehouse 1", Kind: "warehouse", Latitude: 51.9, Longitude: 4.1,
		OwnerClientID: &clientA.ID,
	})
	require.NoError(t, err)

	found, err := facilities.Lookup(t.Context(), callerA, "ACME-WH01")
	require.NoError(t, err)
	assert.Equal(t, "ACME-WH01", found.Code)
	assertLookupCode(t, facilities, callerA, "NOPE1", "location.facility_not_found")
	assertLookupCode(t, facilities, callerB, "ACME-WH01", "location.facility_not_found")

	_, err = facilities.Deactivate(t.Context(), admin, "ACME-WH01", warehouse.Version)
	require.NoError(t, err)
	assertLookupCode(t, facilities, callerA, "ACME-WH01", "location.facility_inactive")
}

func assertLookupCode(t *testing.T, facilities *service.Facilities, p entity.Principal, code, wantCode string) {
	t.Helper()
	_, err := facilities.Lookup(t.Context(), p, code)
	var appErr *apperr.Error
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, wantCode, appErr.Code)
	assert.ErrorIs(t, err, apperr.ErrValidation, "a lookup failure is a 422")
	assert.Equal(t, []apperr.FieldError{{Field: "location.facility_code", Message: appErr.Fields[0].Message}}, appErr.Fields)
}

// Two edits that read the same version: the second to write gets 412, not a silent overwrite.
func TestTheSecondOfTwoEditsAtTheSameVersionIsStale(t *testing.T) {
	pool, _ := testdb.New(t)
	facilities := service.NewFacilities(repository.NewFacilityRepository(pool), database.NewTxManager(pool), time.Now)
	admin := entity.Principal{Role: entity.RoleAdmin}
	first, second := "Rotterdam Europoort", "Rotterdam Maasvlakte"

	_, err := facilities.Edit(t.Context(), admin, "NLRTM", 1, entity.FacilityChanges{Name: &first})
	require.NoError(t, err)
	_, err = facilities.Edit(t.Context(), admin, "NLRTM", 1, entity.FacilityChanges{Name: &second})

	require.ErrorIs(t, err, apperr.ErrPreconditionFailed)
	stored, err := facilities.Get(t.Context(), admin, "NLRTM")
	require.NoError(t, err)
	assert.Equal(t, first, stored.Name)
	assert.Equal(t, int64(2), stored.Version)
}
