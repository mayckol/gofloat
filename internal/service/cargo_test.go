package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

type unavailableCargoFacility struct {
	err error
}

func (f unavailableCargoFacility) LockForOwner(context.Context, entity.Principal, entity.Principal, string) (entity.Facility, error) {
	return entity.Facility{}, f.err
}

type cargoBookingStore struct {
	database.CargoStore
	bookings []entity.Cargo
}

func (s *cargoBookingStore) Insert(_ context.Context, _ entity.Principal, c entity.Cargo) (entity.Cargo, error) {
	s.bookings = append(s.bookings, c)
	return c, nil
}

type bookingVesselStore struct {
	database.VesselStore
}

func (bookingVesselStore) Lock(_ context.Context, id uuid.UUID) (entity.Vessel, error) {
	return entity.Vessel{ID: id, CapacityTonnes: 10}, nil
}

func (bookingVesselStore) ActiveLoad(context.Context, uuid.UUID, *uuid.UUID) (int64, error) {
	return 0, nil
}

type bookingTx struct{}

func (bookingTx) WithTx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

type bookingKeyStore struct {
	entity.KeyStore
	lookups int
}

func (s *bookingKeyStore) Lookup(keyID string) (entity.KeyRecord, bool, error) {
	s.lookups++
	return s.KeyStore.Lookup(keyID)
}

func TestBookingLeavesNoReservationWhenDestinationLookupFails(t *testing.T) {
	lookupErr := errors.New("facility store unavailable")
	store := &cargoBookingStore{}
	cargoes := service.NewCargoes(store, bookingVesselStore{}, unavailableCargoFacility{err: lookupErr},
		bookingTx{}, nil, func() time.Time { return time.Unix(1, 0) })
	code := "NLRTM"

	result, err := cargoes.Book(t.Context(), entity.Principal{ID: uuid.New(), Role: entity.RoleOperator}, service.CargoBooking{
		Description: "Grain", WeightTonnes: 2, VesselID: uuid.New(),
		Origin: entity.NewLocation(1, 2, nil, nil), Destination: entity.Location{FacilityCode: &code},
	})

	require.ErrorIs(t, err, lookupErr)
	assert.Equal(t, entity.Cargo{}, result)
	assert.Empty(t, store.bookings, "a destination lookup failure leaves no reservation")
}

func TestBookingLeavesNoReservationWithoutAVerifiedCredential(t *testing.T) {
	for _, tt := range []struct {
		name         string
		credentialID string
		wantErr      error
		wantLookups  int
	}{
		{"missing credential ID", "", apperr.ErrUnauthenticated, 0},
		{"unavailable snapshot", "operator-key", entity.ErrKeysUnavailable, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := &cargoBookingStore{}
			now := func() time.Time { return time.Unix(1, 0) }
			keys := &bookingKeyStore{KeyStore: database.NewKeySnapshot(nil, database.KeySnapshotOptions{Now: now})}
			cargoes := service.NewCargoes(store, bookingVesselStore{}, nil, bookingTx{}, keys, now)
			actor := entity.Principal{ID: uuid.New(), Role: entity.RoleOperator, CredentialID: tt.credentialID}

			result, err := cargoes.Book(t.Context(), actor, service.CargoBooking{
				Description: "Grain", WeightTonnes: 2, VesselID: uuid.New(),
				Origin: entity.NewLocation(1, 2, nil, nil), Destination: entity.NewLocation(3, 4, nil, nil),
			})

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, entity.Cargo{}, result)
			assert.Empty(t, store.bookings)
			assert.Equal(t, tt.wantLookups, keys.lookups, "credential lookups")
		})
	}
}
