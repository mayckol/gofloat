//go:build integration

package service_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestCatalogReadsRejectPrincipalsWithoutPlacesRead(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	places := service.NewPlaces(database.NewPlacesRepository(pool), database.NewTxManager(pool), nil, time.Now)
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	viewer := placePrincipal(t, access, "catalog-viewer", entity.RoleViewer)
	admin := placePrincipal(t, access, "catalog-admin", entity.RoleAdmin)
	private, err := places.Create(ctx, admin, entity.NewPlace{
		Code: "WH-OWN", Name: "Owner warehouse", Kind: entity.PlaceKindWarehouse, OwnerClientID: &viewer.ID,
	})
	require.NoError(t, err)

	place, err := places.Get(ctx, viewer, "BRSSZ", false)
	require.NoError(t, err)
	require.Equal(t, "BRSSZ", place.Code)

	for _, tt := range []struct {
		name string
		role entity.Role
	}{
		{name: "empty role"},
		{name: "unknown role", role: "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			principal := viewer
			principal.Role = tt.role
			t.Run("list", func(t *testing.T) {
				page, err := places.List(ctx, principal, service.PlaceListOptions{})
				require.ErrorIs(t, err, apperr.ErrForbidden)
				require.Equal(t, service.PlacePage{}, page)
			})
			t.Run("get", func(t *testing.T) {
				place, err := places.Get(ctx, principal, "BRSSZ", false)
				require.ErrorIs(t, err, apperr.ErrForbidden)
				require.Equal(t, entity.Place{}, place)
			})
			for _, code := range []string{"BRSSZ", private.Code} {
				t.Run("lookup "+code, func(t *testing.T) {
					place, err := places.LookupActive(ctx, principal, code)
					require.ErrorIs(t, err, apperr.ErrForbidden)
					require.Equal(t, entity.Place{}, place)
				})
			}
		})
	}
}

func TestLookupActivePlaceUsesVisibilityBeforeActivity(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	tx := database.NewTxManager(pool)
	places := service.NewPlaces(database.NewPlacesRepository(pool), tx, nil, time.Now)
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	admin := placePrincipal(t, access, "catalog-admin", entity.RoleFleetAdmin)
	owner := placePrincipal(t, access, "warehouse-owner", entity.RoleViewer)
	other := placePrincipal(t, access, "other-warehouse-owner", entity.RoleViewer)
	tracker := placePrincipal(t, access, "catalog-tracker", entity.RoleTracker)
	private, err := places.Create(ctx, admin, entity.NewPlace{
		Code: "WH-OWN", Name: "Owner warehouse", Kind: entity.PlaceKindWarehouse,
		Latitude: -12.345678, Longitude: 78.123456, OwnerClientID: &owner.ID,
	})
	require.NoError(t, err)
	inactive, err := places.Create(ctx, admin, entity.NewPlace{
		Code: "WH-OFF", Name: "Closed warehouse", Kind: entity.PlaceKindWarehouse, OwnerClientID: &owner.ID,
	})
	require.NoError(t, err)
	inactive, err = places.Deactivate(ctx, admin, inactive.Code, inactive.Version)
	require.NoError(t, err)

	cases := []struct {
		name        string
		principal   entity.Principal
		code        string
		wantErrCode string
		latitude    float64
		longitude   float64
	}{
		{name: "public", principal: other, code: "BRSSZ", latitude: -23.959, longitude: -46.308},
		{name: "owned", principal: owner, code: private.Code, latitude: -12.345678, longitude: 78.123456},
		{name: "platform", principal: tracker, code: private.Code, latitude: -12.345678, longitude: 78.123456},
		{name: "unknown", principal: other, code: "WH-UNKNOWN", wantErrCode: "location.place_not_found"},
		{name: "hidden active", principal: other, code: private.Code, wantErrCode: "location.place_not_found"},
		{name: "hidden inactive", principal: other, code: inactive.Code, wantErrCode: "location.place_not_found"},
		{name: "owned inactive", principal: owner, code: inactive.Code, wantErrCode: "location.place_inactive"},
		{name: "platform inactive", principal: tracker, code: inactive.Code, wantErrCode: "location.place_inactive"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got, err := places.LookupActive(ctx, tt.principal, tt.code)
			var locked entity.Place
			lockErr := tx.WithTx(t.Context(), func(ctx context.Context) error {
				var err error
				locked, err = places.LookupActiveForWrite(ctx, tt.principal, tt.code)
				return err
			})
			if tt.wantErrCode != "" {
				requirePlaceError(t, err, apperr.ErrValidation, tt.wantErrCode)
				requirePlaceError(t, lockErr, apperr.ErrValidation, tt.wantErrCode)
				require.Equal(t, entity.Place{}, got)
				require.Equal(t, entity.Place{}, locked)
				return
			}
			require.NoError(t, err)
			require.NoError(t, lockErr)
			require.Equal(t, tt.code, got.Code)
			require.Equal(t, tt.latitude, got.Latitude)
			require.Equal(t, tt.longitude, got.Longitude)
			require.Equal(t, got, locked)
		})
	}

	newLatitude, newLongitude := 10.567891, -20.123456
	edited, err := places.Patch(ctx, admin, inactive.Code, inactive.Version, entity.PlacePatch{
		Latitude: &newLatitude, Longitude: &newLongitude,
	})
	require.NoError(t, err)
	reactivated, err := places.Reactivate(ctx, admin, inactive.Code, edited.Version)
	require.NoError(t, err)
	got, err := places.LookupActive(ctx, owner, inactive.Code)
	require.NoError(t, err)
	require.Equal(t, reactivated, got)
	require.Equal(t, newLatitude, got.Latitude)
	require.Equal(t, newLongitude, got.Longitude)
}

func TestLookupActiveForWriteSerializesWithDeactivation(t *testing.T) {
	pool, _ := testdb.New(t)
	tx := database.NewTxManager(pool)
	places := service.NewPlaces(database.NewPlacesRepository(pool), tx, nil, time.Now)
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	admin := placePrincipal(t, access, "catalog-admin", entity.RoleAdmin)
	viewer := placePrincipal(t, access, "catalog-viewer", entity.RoleViewer)
	_, err := places.LookupActiveForWrite(t.Context(), viewer, "BRSSZ")
	require.ErrorContains(t, err, "requires a transaction")

	for _, tt := range []struct {
		name        string
		code        string
		lookupFirst bool
	}{
		{name: "location write first", code: "USZZ8", lookupFirst: true},
		{name: "deactivation first", code: "USZZ9"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			place, err := places.Create(t.Context(), admin, entity.NewPlace{
				Code: tt.code, Name: tt.name, Kind: entity.PlaceKindDepot, Latitude: 12, Longitude: -24,
			})
			require.NoError(t, err)
			lookup := func(ctx context.Context) (entity.Place, error) {
				return places.LookupActiveForWrite(ctx, viewer, place.Code)
			}
			deactivate := func(ctx context.Context) (entity.Place, error) {
				return places.Deactivate(ctx, admin, place.Code, place.Version)
			}
			first, second := deactivate, lookup
			if tt.lookupFirst {
				first, second = lookup, deactivate
			}

			pending := make(chan error, 1)
			err = tx.WithTx(t.Context(), func(ctx context.Context) error {
				var pid int
				require.NoError(t, database.QuerierFrom(ctx, pool).QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
				got, err := first(ctx)
				require.NoError(t, err)
				if tt.lookupFirst {
					require.Equal(t, place, got)
				}
				go func() {
					pending <- tx.WithTx(t.Context(), func(ctx context.Context) error {
						_, err := second(ctx)
						return err
					})
				}()
				waitUntilBlockedBy(t, pool, pid, pending)
				return nil
			})
			require.NoError(t, err)
			select {
			case err = <-pending:
			case <-t.Context().Done():
				t.Fatal("second transaction did not finish")
			case <-time.After(10 * time.Second):
				t.Fatal("second transaction did not finish after the first commit")
			}
			if tt.lookupFirst {
				require.NoError(t, err)
			} else {
				requirePlaceError(t, err, apperr.ErrValidation, "location.place_inactive")
			}
			stored, err := places.Get(t.Context(), viewer, place.Code, true)
			require.NoError(t, err)
			require.NotNil(t, stored.DeactivatedAt)
			require.Equal(t, int32(2), stored.Version)
		})
	}
}

func TestLookupActiveForWriteReturnsNoCoordinatesWhenTheKeyExpiresDuringAnEdit(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	tx := database.NewTxManager(pool)
	var clock atomic.Int64
	expiry := time.Date(2027, time.March, 1, 12, 0, 0, 0, time.UTC)
	clock.Store(expiry.Add(-time.Nanosecond).UnixNano())
	places := service.NewPlaces(database.NewPlacesRepository(pool), tx, nil, func() time.Time {
		return time.Unix(0, clock.Load())
	})
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	admin := placePrincipal(t, access, "catalog-admin", entity.RoleAdmin)
	owner := placePrincipal(t, access, "warehouse-owner", entity.RoleViewer)
	owner.CredentialExpiresAt = expiry
	place, err := places.Create(ctx, admin, entity.NewPlace{
		Code: "WH-OWN", Name: "Owner warehouse", Kind: entity.PlaceKindWarehouse,
		Latitude: -12.345678, Longitude: 78.123456, OwnerClientID: &owner.ID,
	})
	require.NoError(t, err)

	pending := make(chan error, 1)
	var resolved entity.Place
	err = tx.WithTx(ctx, func(ctx context.Context) error {
		var pid int
		require.NoError(t, database.QuerierFrom(ctx, pool).QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
		latitude := 22.25
		_, err := places.Patch(ctx, admin, place.Code, place.Version, entity.PlacePatch{Latitude: &latitude})
		require.NoError(t, err)
		go func() {
			pending <- tx.WithTx(t.Context(), func(ctx context.Context) error {
				var err error
				resolved, err = places.LookupActiveForWrite(ctx, owner, place.Code)
				return err
			})
		}()
		waitUntilBlockedBy(t, pool, pid, pending)
		clock.Store(expiry.UnixNano())
		return nil
	})
	require.NoError(t, err)
	select {
	case err = <-pending:
		require.ErrorIs(t, err, apperr.ErrUnauthenticated)
		require.Equal(t, entity.Place{}, resolved)
	case <-time.After(10 * time.Second):
		t.Fatal("lookup did not finish after the edit committed")
	}
	stored, err := places.Get(ctx, admin, place.Code, false)
	require.NoError(t, err)
	require.Equal(t, 22.25, stored.Latitude)
}

func TestCreatePlaceChecksExpiryBeforeAttemptingTheInsert(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	expiry := time.Date(2027, time.March, 1, 12, 0, 0, 0, time.UTC)
	places := service.NewPlaces(database.NewPlacesRepository(pool), database.NewTxManager(pool), nil, func() time.Time {
		return expiry
	})
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	admin := placePrincipal(t, access, "catalog-admin", entity.RoleAdmin)
	admin.CredentialExpiresAt = expiry
	// BRSSZ already exists. The expired credential should receive 401 before the insert can detect a conflict.
	place, err := places.Create(ctx, admin, entity.NewPlace{
		Code: "BRSSZ", Name: "Duplicate code", Kind: entity.PlaceKindSeaport,
	})
	require.ErrorIs(t, err, apperr.ErrUnauthenticated)
	require.Equal(t, entity.Place{}, place)
}

func TestListPlacesFiltersEveryPageForTheCurrentReader(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	places := service.NewPlaces(database.NewPlacesRepository(pool), database.NewTxManager(pool), nil, time.Now)
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	admin := placePrincipal(t, access, "places-admin", entity.RoleAdmin)
	a := placePrincipal(t, access, "places-a", entity.RoleViewer)
	b := placePrincipal(t, access, "places-b", entity.RoleOperator)
	tracker := placePrincipal(t, access, "places-tracker", entity.RoleTracker)
	for _, in := range []entity.NewPlace{
		{Code: "AAAAB", Name: "Public warehouse", Kind: entity.PlaceKindWarehouse},
		{Code: "AAB", Name: "Warehouse A", Kind: entity.PlaceKindWarehouse, OwnerClientID: &a.ID},
		{Code: "AAC", Name: "Warehouse B", Kind: entity.PlaceKindWarehouse, OwnerClientID: &b.ID},
		{Code: "AAD", Name: "Closed warehouse A", Kind: entity.PlaceKindWarehouse, OwnerClientID: &a.ID},
		{Code: "AAE", Name: "Depot A", Kind: entity.PlaceKindDepot, OwnerClientID: &a.ID},
		{Code: "AAF", Name: "Second warehouse A", Kind: entity.PlaceKindWarehouse, OwnerClientID: &a.ID},
		{Code: "AAG", Name: "Second warehouse B", Kind: entity.PlaceKindWarehouse, OwnerClientID: &b.ID},
	} {
		_, err := places.Create(ctx, admin, in)
		require.NoError(t, err)
	}
	_, err := places.Deactivate(ctx, admin, "AAD", 1)
	require.NoError(t, err)
	first, err := places.List(ctx, a, service.PlaceListOptions{Kind: entity.PlaceKindWarehouse, Limit: 2})
	require.NoError(t, err)
	require.NotNil(t, first.NextCursor)
	for _, tt := range []struct {
		name      string
		principal entity.Principal
		inactive  bool
		cursor    string
		pages     [][]string
	}{
		{"owner A", a, false, "", [][]string{{"AAAAB", "AAB"}, {"AAF"}}},
		{"owner B", b, false, "", [][]string{{"AAAAB", "AAC"}, {"AAG"}}},
		{"tracker", tracker, false, "", [][]string{{"AAAAB", "AAB"}, {"AAC", "AAF"}, {"AAG"}}},
		{"include inactive", a, true, "", [][]string{{"AAAAB", "AAB"}, {"AAD", "AAF"}}},
		{"reuse A cursor as B", b, false, *first.NextCursor, [][]string{{"AAC", "AAG"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := service.PlaceListOptions{Kind: entity.PlaceKindWarehouse, IncludeInactive: tt.inactive, Limit: 2, Cursor: tt.cursor}
			checkPlacePages(t, places, tt.principal, opts, tt.pages)
		})
	}
}

func checkPlacePages(t *testing.T, places *service.Places, principal entity.Principal, opts service.PlaceListOptions, want [][]string) {
	t.Helper()
	for i, codes := range want {
		page, err := places.List(t.Context(), principal, opts)
		require.NoError(t, err)
		got := make([]string, 0, len(page.Data))
		for _, place := range page.Data {
			got = append(got, place.Code)
		}
		require.Equal(t, codes, got, "page %d", i+1)
		if i == len(want)-1 {
			require.Nil(t, page.NextCursor)
			return
		}
		require.NotNil(t, page.NextCursor)
		opts.Cursor = *page.NextCursor
	}
}

func TestPlaceConditionalWritesUseTheCurrentVersion(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	tx := database.NewTxManager(pool)
	places := service.NewPlaces(database.NewPlacesRepository(pool), tx, nil, time.Now)
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	a := placePrincipal(t, access, "first-catalog-editor", entity.RoleAdmin)
	b := placePrincipal(t, access, "second-catalog-editor", entity.RoleFleetAdmin)
	before, err := places.Create(ctx, a, entity.NewPlace{
		Code: "ZZABC", Name: "Original", Kind: entity.PlaceKindTerminal, Latitude: 5, Longitude: -10,
	})
	require.NoError(t, err)

	winnerName, loserName := "Winner", "Loser"
	var winner entity.Place
	loser := make(chan error, 1)
	err = tx.WithTx(ctx, func(ctx context.Context) error {
		var pid int
		require.NoError(t, database.QuerierFrom(ctx, pool).QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
		var err error
		winner, err = places.Patch(ctx, a, before.Code, before.Version, entity.PlacePatch{Name: &winnerName})
		require.NoError(t, err)
		go func() {
			_, err := places.Patch(t.Context(), b, before.Code, before.Version, entity.PlacePatch{Name: &loserName})
			loser <- err
		}()
		waitUntilBlockedBy(t, pool, pid, loser)
		return nil
	})
	require.NoError(t, err)
	select {
	case err = <-loser:
		require.ErrorIs(t, err, apperr.ErrPreconditionFailed)
	case <-time.After(10 * time.Second):
		t.Fatal("competing edit did not finish after the first commit")
	}

	stored, err := places.Get(ctx, a, before.Code, false)
	require.NoError(t, err)
	require.Equal(t, winner, stored)
	require.Equal(t, winnerName, stored.Name)
	require.Equal(t, int32(2), stored.Version)
	require.Equal(t, a.ID, stored.CreatedBy)
	require.Equal(t, a.ID, stored.UpdatedBy)

	retried, err := places.Patch(ctx, b, before.Code, stored.Version, entity.PlacePatch{Name: &loserName})
	require.NoError(t, err)
	require.Equal(t, int32(3), retried.Version)
	require.Equal(t, loserName, retried.Name)
	require.Equal(t, a.ID, retried.CreatedBy)
	require.Equal(t, b.ID, retried.UpdatedBy)
	require.Equal(t, before.CreatedAt, retried.CreatedAt)
	require.Equal(t, before.Latitude, retried.Latitude)
	require.Equal(t, before.Longitude, retried.Longitude)

	checkPlaceTransitionVersions(t, places, a, b, retried)
}

func checkPlaceTransitionVersions(t *testing.T, places *service.Places, a, b entity.Principal, active entity.Place) {
	t.Helper()
	ctx := t.Context()
	inactive, err := places.Deactivate(ctx, a, active.Code, active.Version)
	require.NoError(t, err)
	for _, tt := range []struct {
		name    string
		write   func(context.Context, entity.Principal, string, int32) (entity.Place, error)
		code    string
		version int32
		want    error
	}{
		{"stale satisfied deactivation", places.Deactivate, active.Code, active.Version, apperr.ErrPreconditionFailed},
		{"stale reactivation", places.Reactivate, active.Code, active.Version, apperr.ErrPreconditionFailed},
		{"unknown deactivation", places.Deactivate, "ZZABD", 1, apperr.ErrNotFound},
		{"unknown reactivation", places.Reactivate, "ZZABD", 1, apperr.ErrNotFound},
		{"unknown edit", func(ctx context.Context, p entity.Principal, code string, v int32) (entity.Place, error) {
			return places.Patch(ctx, p, code, v, entity.PlacePatch{})
		}, "ZZABD", 1, apperr.ErrNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.write(ctx, b, tt.code, tt.version)
			require.ErrorIs(t, err, tt.want)
		})
	}
	repeated, err := places.Deactivate(ctx, b, inactive.Code, inactive.Version)
	require.NoError(t, err)
	require.Equal(t, inactive, repeated)
	stored, err := places.Get(ctx, b, inactive.Code, true)
	require.NoError(t, err)
	require.Equal(t, inactive, stored)
}

func placePrincipal(t *testing.T, access *service.APIAccess, name string, role entity.Role) entity.Principal {
	t.Helper()
	client, err := access.CreateClient(t.Context(), name, string(role))
	require.NoError(t, err)
	return entity.Principal{Kind: entity.PrincipalClient, ID: client.ID, Role: role}
}

func requirePlaceError(t *testing.T, err, kind error, code string) {
	t.Helper()
	require.ErrorIs(t, err, kind)
	var problem *apperr.Error
	require.True(t, errors.As(err, &problem), "error %v should carry a problem code", err)
	require.Equal(t, code, problem.Code)
}
