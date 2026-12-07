//go:build integration

// Package testdb gives integration tests an isolated Postgres schema with the embedded migrations applied.
package testdb

import (
	"context"
	"crypto/rand"
	"io/fs"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	dockercontainer "github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/mayckol/gofloat/internal/infra/database"
)

// Image is the Postgres image the tests run on. docker-compose.yml runs the same tag.
const Image = "postgres:18.6-alpine"

// bound is the longest the container may take to start, image pull included, and the longest one
// schema statement may take, so a broken run fails instead of hanging.
const bound = 2 * time.Minute

// server is the package's one container. The first call to New starts it; Ryuk, the reaper
// testcontainers starts next to it, removes it 10-15 s after the test binary exits, so a check for
// leftover containers must poll for about 20 s.
var server struct {
	once sync.Once
	url  string
	err  error
}

// New returns a pool whose search_path is a new schema with every embedded migration applied, and
// a DATABASE_URL for the same schema. Every call in a package shares one Postgres container. When
// the test ends, the pool is closed and the schema dropped with everything in it.
func New(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	serverURL := startServer(t)
	schema := "test_" + strings.ToLower(rand.Text())
	run(t, serverURL, "CREATE SCHEMA "+schema)
	t.Cleanup(func() { run(t, serverURL, "DROP SCHEMA "+schema+" CASCADE") })

	schemaURL := withSearchPath(t, serverURL, schema)
	_, err := database.Migrate(t.Context(), schemaURL)
	require.NoError(t, err)
	pool, err := pgxpool.New(t.Context(), schemaURL)
	require.NoError(t, err)
	// Registered after the drop, so it runs before it: cleanups run last in, first out.
	t.Cleanup(pool.Close)
	return pool, schemaURL
}

// LatestVersion reads the highest NNNNNN prefix of the up files embedded in package database, the
// version a fully migrated schema is at.
func LatestVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(database.Migrations, "*.up.sql")
	require.NoError(t, err)
	require.NotEmpty(t, names, "no migration is embedded")
	var latest uint
	for _, name := range names {
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseUint(prefix, 10, 64)
		require.NoError(t, err, "migration %s has no numeric prefix", name)
		latest = max(latest, uint(version))
	}
	return latest
}

func startServer(t *testing.T) string {
	t.Helper()
	server.once.Do(func() {
		// Not t.Context(): the container outlives the test that starts it.
		ctx, cancel := context.WithTimeout(context.Background(), bound)
		defer cancel()
		_, server.url, server.err = runContainer(ctx)
	})
	require.NoError(t, server.err, "the Postgres container did not start")
	return server.url
}

// Stoppable is a Postgres container of one test's own that the test stops and starts again to
// cause an outage. Start brings it back on the same port with the same data, so URL stays valid.
type Stoppable struct {
	// URL is a DATABASE_URL for the container's postgres database, every embedded migration applied.
	URL       string
	container *testcontainers.DockerContainer
}

// NewStoppable starts a Postgres container for the calling test alone and applies the embedded
// migrations to its public schema. The container is removed when the test ends.
func NewStoppable(t *testing.T) *Stoppable {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	// Docker gives a container a new ephemeral port each time it starts, so the port is fixed up front.
	hostPort := freePort(t)
	container, serverURL, err := runContainer(ctx, testcontainers.WithHostConfigModifier(func(hostConfig *dockercontainer.HostConfig) {
		hostConfig.PortBindings = network.PortMap{network.MustParsePort("5432/tcp"): {{HostPort: hostPort}}}
	}))
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err, "the Postgres container did not start")
	_, err = database.Migrate(ctx, serverURL)
	require.NoError(t, err)
	return &Stoppable{URL: serverURL, container: container}
}

// Stop shuts Postgres down; connections to URL fail until Start.
func (s *Stoppable) Stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	require.NoError(t, s.container.Stop(ctx, nil), "the Postgres container did not stop")
}

// Start starts Postgres again and returns once it accepts connections on URL.
func (s *Stoppable) Start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	require.NoError(t, s.container.Start(ctx), "the Postgres container did not start again")
	// The wait strategy passes on the logs of the first start, and Postgres answers "starting up"
	// for a moment after it listens, so readiness is a connection that succeeds.
	require.NoError(t, acceptsConnections(ctx, s.URL), "Postgres does not accept connections after a restart")
}

func freePort(t *testing.T) string {
	t.Helper()
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", ":0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	return port
}

func acceptsConnections(ctx context.Context, serverURL string) error {
	for {
		conn, err := pgx.Connect(ctx, serverURL)
		if err == nil {
			return conn.Close(ctx)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func runContainer(ctx context.Context, options ...testcontainers.ContainerCustomizer) (*testcontainers.DockerContainer, string, error) {
	options = append([]testcontainers.ContainerCustomizer{
		testcontainers.WithEnv(map[string]string{"POSTGRES_PASSWORD": "postgres"}),
		testcontainers.WithExposedPorts("5432/tcp"),
		// The image starts Postgres once to initialise the data folder, stops it, then starts it for good.
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
			wait.ForListeningPort("5432/tcp"),
		),
	}, options...)
	container, err := testcontainers.Run(ctx, Image, options...)
	if err != nil {
		return container, "", err
	}
	host, err := container.Host(ctx)
	if err != nil {
		return container, "", err
	}
	port, err := container.MappedPort(ctx, "5432/tcp")
	if err != nil {
		return container, "", err
	}
	return container, "postgres://postgres:postgres@" + net.JoinHostPort(host, port.Port()) + "/postgres?sslmode=disable", nil
}

// run executes sql on a connection of its own. It uses its own context because cleanups run after
// the test's context is cancelled.
func run(t *testing.T, serverURL, sql string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	conn, err := pgx.Connect(ctx, serverURL)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, sql)
	require.NoError(t, err)
}

func withSearchPath(t *testing.T, serverURL, schema string) string {
	t.Helper()
	u, err := url.Parse(serverURL)
	require.NoError(t, err)
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	return u.String()
}
