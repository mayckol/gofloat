//go:build integration

package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/testdb"
)

func TestCargoRepositoryScopesReadsAndWrites(t *testing.T) {
	f := newCargoFixture(t)
	a := f.insert(t, f.ownerA, f.booking(1, f.vessel, 1))
	input := f.booking(2, f.vessel, 2)
	input.OwnerClientID, input.CreatedBy, input.UpdatedBy = f.ownerA.ID, f.ownerA.ID, f.ownerA.ID
	input.Status, input.Version = entity.CargoStatusDelivered, 17
	b := f.insert(t, f.ownerB, input)
	require.Equal(t, f.ownerB.ID, b.OwnerClientID)
	require.Equal(t, f.ownerB.ID, b.CreatedBy)
	require.Equal(t, f.ownerB.ID, b.UpdatedBy)
	require.Equal(t, entity.CargoStatusPending, b.Status)
	require.EqualValues(t, 1, b.Version)
	require.Equal(t, input.CreatedAt.UTC(), b.CreatedAt)
	require.Equal(t, b.CreatedAt, b.UpdatedAt)

	ctx := t.Context()
	visible, err := f.cargoes.List(ctx, scopeOf(f.ownerA), database.CargoQuery{Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []entity.Cargo{a}, visible)
	visible, err = f.cargoes.List(ctx, scopeOf(f.tracker), database.CargoQuery{Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []entity.Cargo{b, a}, visible)
	got, err := f.cargoes.Get(ctx, scopeOf(f.tracker), b.ID)
	require.NoError(t, err)
	require.Equal(t, b, got)

	for _, tt := range []struct {
		name    string
		id      uuid.UUID
		version int64
	}{
		{"foreign current version", b.ID, b.Version},
		{"foreign stale version", b.ID, b.Version + 1},
		{"missing cargo", uuid.UUID{15: 99}, b.Version},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.cargoes.Get(t.Context(), scopeOf(f.ownerA), tt.id)
			require.ErrorIs(t, err, database.ErrNotFound)
			err = f.tx.WithTx(t.Context(), func(ctx context.Context) error {
				_, err := f.cargoes.Lock(ctx, scopeOf(f.ownerA), tt.id)
				return err
			})
			require.ErrorIs(t, err, database.ErrNotFound)

			// Exercise the write itself, even though a caller would ordinarily stop at Lock.
			attempt := b
			attempt.ID, attempt.Version, attempt.Status = tt.id, tt.version, entity.CargoStatusCancelled
			err = f.tx.WithTx(t.Context(), func(ctx context.Context) error {
				_, err := f.cargoes.Update(ctx, scopeOf(f.ownerA), f.ownerA.ID, attempt)
				return err
			})
			require.ErrorIs(t, err, database.ErrNotFound)
		})
	}

	got, err = f.cargoes.Get(ctx, scopeOf(f.ownerB), b.ID)
	require.NoError(t, err)
	require.Equal(t, b, got)
}

func TestCargoRepositoryUpdatePreservesOwnershipAndChecksVersion(t *testing.T) {
	f := newCargoFixture(t)
	before := f.insert(t, f.ownerB, f.booking(1, f.vessel, 3.125))
	proposed := before
	proposed.Description = "Revised shipment"
	proposed.Origin = entity.NewLocation(40.123456, -8.654321, nil, nil)
	proposed.WeightTonnes = 4.875
	proposed.UpdatedAt = f.createdAt.Add(time.Minute)
	proposed.OwnerClientID, proposed.CreatedBy, proposed.UpdatedBy = f.ownerA.ID, f.ownerA.ID, f.ownerA.ID

	var saved entity.Cargo
	err := f.tx.WithTx(t.Context(), func(ctx context.Context) error {
		row, err := f.cargoes.Lock(ctx, scopeOf(f.admin), before.ID)
		require.NoError(t, err)
		wantLocked := before
		wantLocked.OwnerRole = f.ownerB.Role
		require.Equal(t, wantLocked, row)
		_, err = f.vessels.Lock(ctx, before.VesselID)
		require.NoError(t, err)
		saved, err = f.cargoes.Update(ctx, scopeOf(f.admin), f.admin.ID, proposed)
		return err
	})
	require.NoError(t, err)
	want := before
	want.Description, want.Origin, want.WeightTonnes = proposed.Description, proposed.Origin, proposed.WeightTonnes
	want.Version++
	want.UpdatedBy, want.UpdatedAt = f.admin.ID, proposed.UpdatedAt.UTC()
	require.Equal(t, want, saved)

	proposed.Description = "Stale edit"
	err = f.tx.WithTx(t.Context(), func(ctx context.Context) error {
		_, err := f.cargoes.Lock(ctx, scopeOf(f.ownerB), before.ID)
		require.NoError(t, err)
		_, err = f.vessels.Lock(ctx, before.VesselID)
		require.NoError(t, err)
		_, err = f.cargoes.Update(ctx, scopeOf(f.ownerB), f.ownerB.ID, proposed)
		return err
	})
	require.ErrorIs(t, err, database.ErrVersionMismatch)
	got, err := f.cargoes.Get(t.Context(), scopeOf(f.ownerB), before.ID)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestCargoRepositoryPagesFilteredTimestampTies(t *testing.T) {
	f := newCargoFixture(t)
	bookings := []struct {
		id     byte
		owner  entity.Principal
		vessel uuid.UUID
		status entity.CargoStatus
		age    time.Duration
	}{
		{1, f.ownerA, f.vessel, entity.CargoStatusPending, time.Second},
		{2, f.ownerA, f.vessel, entity.CargoStatusPending, 0},
		{3, f.ownerB, f.vessel, entity.CargoStatusPending, 0},
		{4, f.ownerA, f.vessel, entity.CargoStatusCancelled, 0},
		{5, f.ownerA, f.otherVessel, entity.CargoStatusPending, 0},
		{6, f.ownerA, f.vessel, entity.CargoStatusPending, 0},
		{7, f.ownerA, f.otherVessel, entity.CargoStatusDelivered, -time.Second},
		{8, f.ownerB, f.vessel, entity.CargoStatusPending, 0},
	}
	expected := make(map[byte]entity.Cargo, len(bookings))
	for _, b := range bookings {
		input := f.booking(b.id, b.vessel, 1)
		input.CreatedAt = input.CreatedAt.Add(-b.age)
		f.insert(t, b.owner, input)
		_, err := f.pool.Exec(t.Context(), "UPDATE cargoes SET status = $1 WHERE id = $2", b.status, input.ID)
		require.NoError(t, err)
		input.Status, input.Version = b.status, 1
		input.OwnerClientID = b.owner.ID
		input.CreatedAt, input.CreatedBy = input.CreatedAt.UTC(), b.owner.ID
		input.UpdatedAt, input.UpdatedBy = input.CreatedAt, b.owner.ID
		expected[b.id] = input
	}
	_, err := f.pool.Exec(t.Context(), "UPDATE facilities SET latitude = 11, longitude = 22 WHERE code = 'NLRTM'")
	require.NoError(t, err)

	for _, tt := range []struct {
		name   string
		status entity.CargoStatus
		vessel *uuid.UUID
		order  []byte
	}{
		{"unfiltered", "", nil, []byte{7, 6, 5, 4, 2, 1}},
		{"status", entity.CargoStatusPending, nil, []byte{6, 5, 2, 1}},
		{"vessel", "", &f.vessel, []byte{6, 4, 2, 1}},
		{"status and vessel", entity.CargoStatusPending, &f.vessel, []byte{6, 2, 1}},
		{"zero vessel ID is still a filter", "", &uuid.UUID{}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := database.CargoQuery{Status: tt.status, VesselID: tt.vessel, Limit: 2}
			for offset := 0; offset < len(tt.order); offset += q.Limit {
				page, err := f.cargoes.List(t.Context(), scopeOf(f.ownerA), q)
				require.NoError(t, err)
				ids := tt.order[offset:min(offset+q.Limit, len(tt.order))]
				require.Len(t, page, len(ids))
				for i, id := range ids {
					require.Equal(t, expected[id], page[i], "cargo at position %d", offset+i)
				}
				last := page[len(page)-1]
				q.AfterCreatedAt, q.AfterID = last.CreatedAt, last.ID
			}
			page, err := f.cargoes.List(t.Context(), scopeOf(f.ownerA), q)
			require.NoError(t, err)
			require.Empty(t, page)
		})
	}
}

func TestVesselActiveLoadUsesAllOwnersAndTheLockedTransaction(t *testing.T) {
	f := newCargoFixture(t)
	err := f.tx.WithTx(t.Context(), func(ctx context.Context) error {
		for _, vessel := range []uuid.UUID{f.vessel, f.otherVessel} {
			_, err := f.vessels.Lock(ctx, vessel)
			require.NoError(t, err)
		}
		bookings := []struct {
			id     byte
			owner  entity.Principal
			vessel uuid.UUID
			status entity.CargoStatus
			weight float64
		}{
			{1, f.ownerA, f.vessel, entity.CargoStatusPending, 0.100},
			{2, f.ownerB, f.vessel, entity.CargoStatusInTransit, 0.200},
			{3, f.ownerB, f.vessel, entity.CargoStatusPending, 9.699},
			{4, f.ownerA, f.vessel, entity.CargoStatusDelivered, 20},
			{5, f.ownerB, f.vessel, entity.CargoStatusCancelled, 30},
			{6, f.ownerB, f.otherVessel, entity.CargoStatusPending, 8},
		}
		for _, b := range bookings {
			c, err := f.cargoes.Insert(ctx, b.owner.ID, f.booking(b.id, b.vessel, b.weight))
			require.NoError(t, err)
			c.Status = b.status
			_, err = f.cargoes.Update(ctx, scopeOf(b.owner), b.owner.ID, c)
			require.NoError(t, err)
		}

		for _, tt := range []struct {
			name    string
			vessel  uuid.UUID
			exclude *uuid.UUID
			load    int64
		}{
			{"both active states", f.vessel, nil, 9999},
			{"exclude a pending booking", f.vessel, &uuid.UUID{15: 3}, 300},
			{"exclude an in-transit booking", f.vessel, &uuid.UUID{15: 2}, 9799},
			{"exclude a closed booking", f.vessel, &uuid.UUID{15: 4}, 9999},
			{"exclude another vessel's booking", f.vessel, &uuid.UUID{15: 6}, 9999},
			{"no active bookings after exclusion", f.otherVessel, &uuid.UUID{15: 6}, 0},
		} {
			load, err := f.vessels.ActiveLoad(ctx, tt.vessel, tt.exclude)
			require.NoError(t, err, tt.name)
			require.Equal(t, tt.load, load, tt.name)
		}

		// The aggregate must report the full load even when it exceeds capacity.
		for _, tt := range []struct {
			id   byte
			load int64
		}{
			{7, 10000},
			{8, 10001},
		} {
			_, err := f.cargoes.Insert(ctx, f.ownerB.ID, f.booking(tt.id, f.vessel, 0.001))
			require.NoError(t, err, "insert booking %d", tt.id)
			load, err := f.vessels.ActiveLoad(ctx, f.vessel, nil)
			require.NoError(t, err, "load after inserting booking %d", tt.id)
			require.Equal(t, tt.load, load, "load after inserting booking %d", tt.id)
		}
		return nil
	})
	require.NoError(t, err)
}

type cargoFixture struct {
	pool                *pgxpool.Pool
	cargoes             database.CargoStore
	vessels             database.VesselStore
	tx                  database.TxManager
	ownerA, ownerB      entity.Principal
	admin, tracker      entity.Principal
	vessel, otherVessel uuid.UUID
	createdAt           time.Time
}

func newCargoFixture(t *testing.T) cargoFixture {
	t.Helper()
	pool, _ := testdb.New(t)
	f := cargoFixture{
		pool:        pool,
		cargoes:     repository.NewCargoRepository(pool),
		vessels:     repository.NewVesselRepository(pool),
		tx:          database.NewTxManager(pool),
		ownerA:      entity.Principal{Kind: entity.PrincipalClient, ID: uuid.UUID{15: 11}, Name: "owner-a", Role: entity.RoleOperator},
		ownerB:      entity.Principal{Kind: entity.PrincipalClient, ID: uuid.UUID{15: 12}, Name: "owner-b", Role: entity.RoleOperator},
		admin:       entity.Principal{Kind: entity.PrincipalClient, ID: uuid.UUID{15: 13}, Name: "administrator", Role: entity.RoleAdmin},
		tracker:     entity.Principal{Kind: entity.PrincipalClient, ID: uuid.UUID{15: 14}, Name: "tracker", Role: entity.RoleTracker},
		vessel:      uuid.UUID{15: 21},
		otherVessel: uuid.UUID{15: 22},
		createdAt:   time.Date(2026, 2, 3, 10, 0, 0, 0, time.FixedZone("UTC+01", 60*60)),
	}
	for _, p := range []entity.Principal{f.ownerA, f.ownerB, f.admin, f.tracker} {
		_, err := pool.Exec(t.Context(), "INSERT INTO api_clients (id, name, role) VALUES ($1, $2, $3)", p.ID, p.Name, p.Role)
		require.NoError(t, err)
	}
	for id, name := range map[uuid.UUID]string{f.vessel: "Atlantic", f.otherVessel: "Pacific"} {
		require.NoError(t, f.vessels.Insert(t.Context(), entity.Vessel{
			ID: id, Name: name, CapacityTonnes: 10, CreatedAt: f.createdAt, CreatedBy: f.admin.ID,
		}))
	}
	return f
}

func (f cargoFixture) booking(id byte, vessel uuid.UUID, weight float64) entity.Cargo {
	code := "NLRTM"
	return entity.Cargo{
		ID:           uuid.UUID{15: id},
		Description:  "Crated instruments",
		WeightTonnes: weight,
		VesselID:     vessel,
		Origin:       entity.NewLocation(40.123456, float64(id), nil, nil),
		Destination:  entity.NewLocation(51.912345, 4.465432, &code, nil),
		CreatedAt:    f.createdAt,
	}
}

func (f cargoFixture) insert(t *testing.T, p entity.Principal, c entity.Cargo) entity.Cargo {
	t.Helper()
	var saved entity.Cargo
	err := f.tx.WithTx(t.Context(), func(ctx context.Context) error {
		_, err := f.vessels.Lock(ctx, c.VesselID)
		require.NoError(t, err)
		saved, err = f.cargoes.Insert(ctx, p.ID, c)
		return err
	})
	require.NoError(t, err)
	return saved
}

// scopeOf is the owner filter the cargo service passes for p (Q28).
func scopeOf(p entity.Principal) *uuid.UUID {
	if p.Role.Has(entity.PermCargoesAll) {
		return nil
	}
	return &p.ID
}
