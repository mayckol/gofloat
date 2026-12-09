//go:build integration

package repository_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/repository"
	"github.com/mayckol/gofloat/internal/testdb"
)

func TestLogisticsSitesLockAndInsertRequireATransaction(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	repo := repository.NewLogisticsSitesRepository(pool)
	actor := uuid.MustParse("019af0d0-0000-7000-8000-000000000020")
	code := "USZZ9"
	in := entity.NewLogisticsSite{Code: code, Unlocode: &code, Name: "Uncommitted depot", Kind: entity.LogisticsSiteKindDepot}

	_, err := repo.Lock(ctx, "BRSSZ")
	require.ErrorContains(t, err, "requires a transaction")

	_, err = repo.Insert(ctx, in, actor)
	require.ErrorContains(t, err, "requires a transaction")
	_, err = repo.GetVisible(ctx, entity.Principal{Role: entity.RoleViewer}, code, true)
	require.ErrorIs(t, err, database.ErrNotFound)
}

func TestLogisticsSiteInsertReportsAConcurrentDuplicateUnderARepeatableReadDefault(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	repeatableReadPool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(repeatableReadPool.Close)

	tx := database.NewTxManager(repeatableReadPool)
	repo := repository.NewLogisticsSitesRepository(repeatableReadPool)
	actor := uuid.MustParse("019af0d0-0000-7000-8000-000000000020")
	viewer := entity.Principal{Role: entity.RoleViewer}
	code := "USZZ9"
	in := entity.NewLogisticsSite{Code: code, Unlocode: &code, Name: "Winning depot", Kind: entity.LogisticsSiteKindDepot}
	var winner entity.LogisticsSite
	err = tx.WithTx(ctx, func(loserCtx context.Context) error {
		// Pin the loser's snapshot if the transaction inherits REPEATABLE READ.
		_, err := repo.GetVisible(loserCtx, viewer, code, true)
		require.ErrorIs(t, err, database.ErrNotFound)
		require.NoError(t, tx.WithTx(ctx, func(winnerCtx context.Context) error {
			var err error
			winner, err = repo.Insert(winnerCtx, in, actor)
			return err
		}))
		in.Name = "Competing depot"
		_, err = repo.Insert(loserCtx, in, actor)
		return err
	})
	require.ErrorIs(t, err, repository.ErrLogisticsSiteCodeTaken)
	stored, err := repo.GetVisible(ctx, viewer, code, true)
	require.NoError(t, err)
	require.Equal(t, winner, stored)
}

func TestLogisticsSitesContinuationSeeksInTheCodeAndOwnerIndexes(t *testing.T) {
	pool, _ := testdb.New(t)
	ctx := t.Context()
	owner, err := database.NewAPIAccessRepository(pool).CreateClient(ctx, uuid.New(), "page-owner", "viewer")
	require.NoError(t, err)
	author := uuid.MustParse("019af0d0-0000-7000-8000-000000000020")
	_, err = pool.Exec(ctx, `
		INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
		SELECT 'Z-' || lpad(i::text, 6, '0'), 'Fixture warehouse ' || i, 'warehouse', 0, 0,
		       CASE WHEN i % 100 = 0 THEN $1::uuid ELSE $2::uuid END, $2, $2
		FROM generate_series(1, 30000) AS series(i)`, owner.ID, author)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "ANALYZE logistics_sites")
	require.NoError(t, err)

	tracer := &logisticsSiteQueryTrace{}
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = tracer
	tracedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(tracedPool.Close)
	repo := repository.NewLogisticsSitesRepository(tracedPool)
	for _, tt := range []struct {
		role      entity.Role
		want      []string
		index     string
		indexUses int
	}{
		{entity.RoleViewer, []string{"Z-020100", "Z-020200", "Z-020300"}, "logistics_sites_owner_code_idx", 2},
		{entity.RoleTracker, []string{"Z-020001", "Z-020002", "Z-020003"}, "logistics_sites_pkey", 1},
	} {
		t.Run(string(tt.role), func(t *testing.T) {
			rows, err := repo.ListVisible(ctx, entity.Principal{ID: owner.ID, Role: tt.role}, entity.LogisticsSiteFilter{
				Kind: entity.LogisticsSiteKindWarehouse, AfterCode: "Z-020000", Limit: 3,
			})
			require.NoError(t, err)
			var codes []string
			for _, row := range rows {
				codes = append(codes, row.Code)
			}
			require.Equal(t, tt.want, codes)

			plan := explainLogisticsSiteQuery(t, pool, tracer.query)
			require.Equal(t, tt.indexUses, strings.Count(plan, "using "+tt.index), "%s", plan)
			seeks := regexp.MustCompile(`Index Cond: [^\n]*code[^\n]* > [^\n]*Z-020000`)
			require.Len(t, seeks.FindAllString(plan, -1), tt.indexUses, "%s", plan)
		})
	}
}

// Capture the real query and bindings so an index regression in the repository changes the plan.
type logisticsSiteQueryTrace struct {
	query pgx.TraceQueryStartData
}

func (t *logisticsSiteQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.query = data
	return ctx
}

func (*logisticsSiteQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func explainLogisticsSiteQuery(t *testing.T, pool *pgxpool.Pool, query pgx.TraceQueryStartData) string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) "+query.SQL, query.Args...)
	require.NoError(t, err)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return strings.Join(lines, "\n")
}
