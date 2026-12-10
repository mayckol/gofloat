//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/testdb"
)

// sentQueries records every statement a pool sends, with its arguments.
type sentQueries struct {
	mu   sync.Mutex
	sent []pgx.TraceQueryStartData
}

func (s *sentQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, data)
	return ctx
}

func (s *sentQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentQueries) take() []pgx.TraceQueryStartData {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

// planNode is the part of an EXPLAIN (FORMAT JSON) node these checks read.
type planNode struct {
	NodeType     string     `json:"Node Type"`
	RelationName string     `json:"Relation Name"`
	IndexName    string     `json:"Index Name"`
	Plans        []planNode `json:"Plans"`
}

func (n planNode) walk(visit func(planNode)) {
	visit(n)
	for _, child := range n.Plans {
		child.walk(visit)
	}
}

// NFR-13 and docs/entities.md, "Indexes and the query each one serves": every list and lookup the API pages
// through is served by its index in key order. The statement each repository call sends is explained with
// sequential scans, bitmap scans and sorts priced out, so the plan shows a Seq Scan or a Sort only when no
// index can serve the query: then a dropped or mismatched index fails here, at any table size.
func TestEveryPagedQueryIsServedByItsIndexWithoutASort(t *testing.T) {
	_, url := testdb.New(t)
	config, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	sent := &sentQueries{}
	config.ConnConfig.Tracer = sent
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	vessels, cargoes := repository.NewVesselRepository(pool), repository.NewCargoRepository(pool)
	tracking, facilities := repository.NewTrackingRepository(pool), repository.NewFacilityRepository(pool)
	outbox := repository.NewOutboxRepository(pool)
	owner, someone := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	newest := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	inTransit := seedCargoInTransit(t, pool)

	tests := []struct {
		name  string
		index string
		call  func(ctx context.Context) error
	}{
		{"vessels in service, newest first", "vessels_created_at_id_idx", func(ctx context.Context) error {
			_, err := vessels.List(ctx, database.VesselQuery{AfterCreatedAt: newest, AfterID: uuid.Max, Limit: 21})
			return err
		}},
		{"a vessel's latest position", "vessel_positions_vessel_id_recorded_at_id_idx", func(ctx context.Context) error {
			_, err := vessels.LatestPosition(ctx, someone)
			return ignoreNotFound(err)
		}},
		{"the load on a vessel (capacity check)", "cargoes_active_vessel_weight_idx", func(ctx context.Context) error {
			_, err := vessels.ActiveLoad(ctx, someone, nil)
			return err
		}},
		{"every client's cargo", "cargoes_created_at_id_idx", func(ctx context.Context) error {
			_, err := cargoes.List(ctx, nil, database.CargoQuery{Limit: 21})
			return err
		}},
		{"one client's cargo", "cargoes_owner_client_id_created_at_id_idx", func(ctx context.Context) error {
			_, err := cargoes.List(ctx, &owner, database.CargoQuery{Limit: 21})
			return err
		}},
		{"one client's cargo in one status", "cargoes_owner_client_id_status_created_at_id_idx", func(ctx context.Context) error {
			_, err := cargoes.List(ctx, &owner, database.CargoQuery{Status: entity.CargoStatusInTransit, Limit: 21})
			return err
		}},
		{"every client's cargo in one status", "cargoes_status_created_at_id_idx", func(ctx context.Context) error {
			_, err := cargoes.List(ctx, nil, database.CargoQuery{Status: entity.CargoStatusPending, Limit: 21})
			return err
		}},
		{"the cargo on one vessel", "cargoes_vessel_id_created_at_id_idx", func(ctx context.Context) error {
			_, err := cargoes.List(ctx, nil, database.CargoQuery{VesselID: &someone, Limit: 21})
			return err
		}},
		{"a cargo's history, internal view", "tracking_entries_cargo_id_recorded_at_id_idx", func(ctx context.Context) error {
			_, err := tracking.History(ctx, database.HistoryQuery{CargoID: inTransit, Limit: 51})
			return err
		}},
		{"a cargo's history, customer view", "tracking_entries_cargo_id_recorded_at_id_idx", func(ctx context.Context) error {
			_, err := tracking.History(ctx, database.HistoryQuery{CargoID: inTransit, CustomerOnly: true, Limit: 51})
			return err
		}},
		{"the vessel's track in a history, internal view", "vessel_positions_vessel_id_recorded_at_id_idx", func(ctx context.Context) error {
			_, err := tracking.History(ctx, database.HistoryQuery{CargoID: inTransit, Limit: 51})
			return err
		}},
		{"the vessel's track in a history, customer view", "vessel_positions_vessel_id_recorded_at_id_idx", func(ctx context.Context) error {
			_, err := tracking.History(ctx, database.HistoryQuery{CargoID: inTransit, CustomerOnly: true, Limit: 51})
			return err
		}},
		{"the facilities a client sees", "facilities_pkey", func(ctx context.Context) error {
			_, err := facilities.List(ctx, database.FacilityQuery{VisibleTo: &owner, Limit: 51})
			return err
		}},
		{"the relay's next batch", "outbox_unpublished_idx", func(ctx context.Context) error {
			_, err := outbox.Unpublished(ctx, 100)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sent.take()
			require.NoError(t, tt.call(t.Context()))
			queries := sent.take()
			require.NotEmpty(t, queries, "the call sent no query")

			var used []string
			for _, q := range queries {
				plan := explainPriced(t, pool, q)
				plan.walk(func(n planNode) {
					assert.NotEqual(t, "Seq Scan", n.NodeType, "no index serves the scan of %s in:\n%s", n.RelationName, q.SQL)
					assert.NotEqual(t, "Sort", n.NodeType, "no index gives the order of:\n%s", q.SQL)
					if n.IndexName != "" {
						used = append(used, n.IndexName)
					}
				})
			}
			assert.Contains(t, used, tt.index)
		})
	}
}

// seedCargoInTransit stores a cargo that left on a vessel which then moved, so a read of its history sends
// both halves: the tracking entries and the vessel's positions in the transit window.
func seedCargoInTransit(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	vessels, cargoes := repository.NewVesselRepository(pool), repository.NewCargoRepository(pool)
	admin, left := uuid.Must(uuid.NewV7()), time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, "INSERT INTO api_clients (id, name, role) VALUES ($1, 'index-checks', $2)", admin, entity.RoleAdmin)
	require.NoError(t, err)
	vessel := entity.Vessel{ID: uuid.Must(uuid.NewV7()), Name: "Index", CapacityTonnes: 10, CreatedAt: left, CreatedBy: admin}
	require.NoError(t, vessels.Insert(ctx, vessel))
	var cargo entity.Cargo
	require.NoError(t, database.NewTxManager(pool).WithTx(ctx, func(ctx context.Context) error {
		if _, err := vessels.Lock(ctx, vessel.ID); err != nil {
			return err
		}
		cargo, err = cargoes.Insert(ctx, admin, entity.Cargo{
			ID: uuid.Must(uuid.NewV7()), Description: "Index", WeightTonnes: 1, VesselID: vessel.ID,
			Origin: entity.NewLocation(1, 1, nil, nil), Destination: entity.NewLocation(2, 2, nil, nil), CreatedAt: left,
		})
		return err
	}))
	require.NoError(t, repository.NewTrackingRepository(pool).Insert(ctx, entity.TrackingEntry{
		ID: uuid.Must(uuid.NewV7()), CargoID: cargo.ID, VesselID: vessel.ID, StatusAtTime: entity.CargoStatusInTransit,
		Source: entity.SourceStatusChange, Visibility: entity.VisibilityCustomer, RecordedAt: left, CreatedBy: admin,
	}))
	for i := range 3 {
		require.NoError(t, vessels.InsertPosition(ctx, entity.VesselPosition{
			ID: uuid.Must(uuid.NewV7()), VesselID: vessel.ID, Location: entity.NewLocation(float64(i), 3, nil, nil),
			RecordedAt: left.Add(time.Duration(i+1) * time.Hour), CreatedBy: admin,
		}))
	}
	return cargo.ID
}

// explainPriced explains q with its own arguments, so the plan is the one Postgres makes for those values,
// with the planner told to avoid sequential scans, bitmap scans and sorts wherever an index can do the work.
func explainPriced(t *testing.T, pool *pgxpool.Pool, q pgx.TraceQueryStartData) planNode {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan", "enable_sort"} {
		_, err := tx.Exec(t.Context(), "SELECT set_config($1, 'off', true)", setting)
		require.NoError(t, err)
	}
	var raw []byte
	require.NoError(t, tx.QueryRow(t.Context(), "EXPLAIN (FORMAT JSON) "+strings.TrimSpace(q.SQL), q.Args...).Scan(&raw))
	var plans []struct {
		Plan planNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal(raw, &plans))
	require.Len(t, plans, 1)
	return plans[0].Plan
}

func ignoreNotFound(err error) error {
	if errors.Is(err, database.ErrNotFound) {
		return nil
	}
	return err
}
