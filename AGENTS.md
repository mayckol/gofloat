# AGENTS.md

Instructions and engineering guardrails for AI coding agents working in **gofloat** (`github.com/mayckol/gofloat`).

---

## 1. Project Overview & Status

**gofloat** is a Go maritime logistics API (vessels, cargoes, immutable movement history, and status events) backed by PostgreSQL, Kafka, OpenTelemetry, and an nginx reverse proxy in front of two stateless API replicas.

- **Go version:** `1.27.4` (`go.mod`)
- **Current wave status (see [`docs/roadmap.md`](docs/roadmap.md)):**
  - **Implemented (Waves 1.1–3.3):** project layout, Zog env config, Zap logging, chi server and middleware, RFC 9457 errors, graceful shutdown, distroless Docker, 2-replica Compose stack behind nginx, smoke tests; PostgreSQL (`pgx/v5`, `sqlc`, `golang-migrate`, `testcontainers-go`); OpenTelemetry/Prometheus/Jaeger/Grafana; DB-backed API keys and roles; Facilities (2.0); Vessels, the position log, the e2e stack and the 80% coverage gate (2.1); Cargoes (2.2); cargo history, status changes and the outbox (2.3); Postgres idempotency keys and the worker's cleanup job (2.4); the outbox relay, Kafka and the audit consumer (2.5); README, Swagger UI at `/docs` (3.1); load, failover and index benchmarks in `docs/benchmarks.md` (3.2); the demo web UI `cmd/demo` (3.3, Q45).

> **Source-of-truth note:** Treat the live codebase, [`docs/decisions.md`](docs/decisions.md), and [`docs/requirements.md`](docs/requirements.md) as authoritative. Two early answers were superseded (wrong JSON field types return **422 `validation.failed`**, not 400; nginx uses **static fixed IPs with no `resolve`/`resolver`**, not DNS re-resolution).

---

## 2. Architecture & Directory Layout

### Layered Dependency Direction

Requests flow strictly downward through interfaces; no lower layer may import an upper layer:

```text
routes.Mount (internal/infra/webserver/routes)      path + method -> Require(permission) -> handler
  -> handler (internal/infra/webserver/handlers)    in.Parse(r) -> service -> out.Send(w)
    -> request/response types (internal/dto)        Zog validation; uses httpx helpers
  -> Services (internal/service)                    business rules, visibility, transactions
    -> Store interfaces (internal/infra/database/interfaces.go)
      <- Postgres repositories (internal/infra/database/repository + sqlc)
Shared: internal/entity (domain types and pure rules), pkg/apperr (error kinds)
```

- **HTTP status codes** exist only in `internal/infra/webserver`.
- **Generated `sqlc` types** must stay inside `internal/infra/database` and be mapped to `internal/entity` types at the repository boundary.
- **Transactions (`WithTx`)** are owned by `internal/service`; HTTP handlers never open transactions.

Cargo writes confirm the Postgres commit. Kafka carries committed status events from the outbox, keyed by cargo ID. For the two POST routes with optional response replay, scope the 2 s lock timeout to the idempotency claim. See [cargo writes and Kafka ingestion](docs/decisions.md#cargo-writes-and-kafka-ingestion-q7-q8-q13-q16).

### Request & Middleware Pipeline

1. **nginx edge (`deploy/nginx/default.conf`, port `8080`):**
   - Sanitizes `X-Request-ID` with `^[A-Za-z0-9._-]{1,64}$` (otherwise generates `$request_id`).
   - Extracts `key_id` from `X-API-Key` via regex (`gf_(live|test)_([0-9A-Za-z]{12})_[0-9A-Za-z]{49}`) so secrets never enter rate-limit zones or logs.
   - Enforces per-key (`20r/s`, burst `40`, skipped on `/livez`, `/readyz`, `/docs`) and per-IP (`100r/s`, burst `200`) `limit_req` (`429`).
   - Enforces `client_max_body_size 1m` (`413`) and denies `/metrics` (`403`).
   - Proxies to static upstream `10.77.13.11:8080` (`api-1`) and `10.77.13.12:8080` (`api-2`) with `max_fails=1 fail_timeout=5s`, `proxy_connect_timeout 1s`, `proxy_read_timeout 20s`, `proxy_next_upstream error timeout` (never `http_5xx`, never `non_idempotent`).
2. **Go HTTP server (`internal/infra/webserver/server.go`):**
   - Outermost `countInFlight` wrapper -> `middleware.Recover` -> `middleware.RequestID` -> `middleware.AccessLog`.
   - `/livez` and `/readyz` stop here so saturated instances still answer health probes.
   - `/api/v1` subrouter adds: `middleware.Timeout` -> `middleware.BodyLimit` -> `middleware.LoadShed` (and, from Wave 1.5–1.6, `otelhttp`, router-wide `Authenticate`, and per-route `Require(permission)`).

### Process Lifecycle & Graceful Shutdown

`cmd/api`, `cmd/worker` and `cmd/demo` run through `internal/infra/lifecycle`:
- `errgroup` + `signal.NotifyContext` for `SIGINT`/`SIGTERM` (registered *before* logging `"starting"`).
- On shutdown signal:
  1. `MarkNotReady()` (`/readyz` immediately answers `503 server.shutting_down`; `/livez` stays `200`).
  2. `Shutdown(ctx)` with `Drain` deadline (`15s`).
  3. If in-flight requests remain: `CancelBase()` (with cause `httpx.ErrShuttingDown`) + `Shutdown(ctx)` with `Grace` deadline (`2s`).
  4. If requests still remain: `Close()` and log `"abandoned requests"` at `warn`.
  5. Wait until `DrainDelay` has elapsed since accepting stopped (`0s` locally, `3s` in `docker-compose.yml`; overlaps drain/grace so nginx observes `ECONNREFUSED` and fails over immediately).
  6. Run registered `AddCloser` hooks in **reverse registration order** under a single shared `Closers` timeout (`2s`).
- `Drain (15s) + Grace (2s) + Closers (2s) = 19s`, strictly under Compose `stop_grace_period: 20s`.

### Directory Layout

```text
cmd/
  api/                      # API binary entrypoint (+ `healthcheck`, `migrate`, `client` and `key` subcommands)
  worker/                   # Worker binary entrypoint: outbox relay, audit consumer, cleanup job (+ `backfill-audit`)
  demo/                     # Demo web UI (Q45): htmx pages behind nginx at /demo/; calls /api/v1 through nginx with
                            #   the role's demo key (keys stay server-side); templates/ and static/ are embedded
  startup_integration_test.go
configs/                    # Zog-validated env configuration (`configs.Load`)
internal/
  entity/                   # Domain types & pure domain rules (no I/O): Facility, Vessel, Location, Role...
  dto/                      # Request types (dto.In: Parse + Zog schema) and response types (dto.Out: Send)
  service/                  # Business rules, visibility (Q34), transaction boundaries
  infra/
    database/               # interfaces.go, pool, tx, errors, key snapshot, migrations/, queries/, seed/, sqlc/
      repository/           # Postgres repositories (APIAccess, Facility, Vessel, Cargo, Tracking, Outbox, Audit, Idempotency, RelayLock): sqlc rows -> internal/entity
    lifecycle/              # Shared errgroup + signal graceful shutdown orchestrator
    logger/                 # Zap JSON logger, context propagation, OTel trace/span extraction, Identity carrier
    messaging/              # Kafka topics, outbox relay, audit consumer, audit backfill, lag metrics
    telemetry/              # OpenTelemetry traces & Prometheus metrics
    webserver/              # chi router, Server (implements lifecycle.Server), /livez & /readyz
      routes/               # routes.Mount: each path and method -> Require(permission) -> handler
      handlers/             # Route handlers (facilities.go, vessels.go, cargoes.go, tracking.go): parse -> service -> send
      httpx/                # Handle adapter, RFC 9457 Problem writer, Decode, IfMatch, JSON responder
      middleware/           # Recover, RequestID, AccessLog, Timeout, BodyLimit, LoadShed, Authenticate, Require
  testbin/                  # Integration test helper for building/running cmd binaries (//go:build integration)
  testdb/                   # Integration test Postgres (testcontainers): one container per package, a fresh schema per test
  testkafka/                # Integration test Kafka (testcontainers, KRaft) that a test can stop and start
pkg/
  apperr/                   # Shared error sentinel kinds and structured *apperr.Error
deploy/
  nginx/                    # nginx gateway config + Go unit tests validating directives and error-page parity
  prometheus/               # Prometheus scrape config and alert rules (obs profile) + Go tests
  grafana/                  # Grafana provisioning and the API overview and Events dashboards (obs profile) + Go tests
api/openapi.yaml            # OpenAPI 3.1 contract
docs/                       # requirements.md, decisions.md, roadmap.md, entities.md, roles.md, use-cases.md, assets/
docker-compose.test.yml     # e2e stack: compose project gofloat-test, in-memory Postgres, nginx on 127.0.0.1:18080
test/
  e2e/smoke.sh              # End-to-end Docker Compose + nginx + failover + rate-limit smoke test
  e2e/*_test.go             # Go e2e tests (//go:build e2e) through nginx, every answer checked against api/openapi.yaml
  load/                     # k6 scenarios, bench seed, EXPLAIN and write-cost scripts (make bench-up, bench-seed, bench-sql, load)
```

---

## 3. Build, Run, Lint & Test Commands

All standard commands are defined in [`Makefile`](Makefile) and verified in [`.github/workflows/ci.yml`](.github/workflows/ci.yml):

| Task | Command | Notes |
|---|---|---|
| Build binaries | `make build` | Builds `bin/api`, `bin/worker` and `bin/demo` (`go build -o bin/ ./cmd/api ./cmd/worker ./cmd/demo`). |
| Run the demo UI locally | `make run-demo` | Loads `.env` and runs `go run ./cmd/demo` on `:8081`, calling the API at `DEMO_API_URL`. |
| Run API locally | `make run` | Loads `.env` safely (plain `KEY=value`, caller env wins) and runs `go run ./cmd/api`. |
| Format code | `make fmt` | Runs `golangci-lint fmt ./...` (`gofmt` + `goimports` with local prefix `github.com/mayckol/gofloat`). |
| Lint code | `make lint` | Runs pinned `golangci-lint@v2.15.0` with `integration` and `e2e` build tags. |
| Verify `go.mod` | `go mod tidy -diff` | Enforced in CI `Lint` job. |
| Unit tests | `make test-unit` | `go test -short ./...` |
| Unit + Integration | `make test` (or `make test-integration`) | `go test -tags integration ./...` (includes untagged unit tests). |
| Coverage gate | `make cover` (CI: `make cover GOTESTFLAGS=-race`) | Unit + integration tests; drops `sqlc/`, `mocks/` and `internal/testbin` from `coverage.out` and fails below 80% (`COVER_MIN`). |
| Go E2E tests | `make docker-down && make docker-test-up && make test-e2e && make docker-test-down` | Runs `test/e2e` through nginx of the `docker-compose.test.yml` stack (project `gofloat-test`, in-memory Postgres, port 18080) with the demo keys; every response is checked against `api/openapi.yaml` (kin-openapi). The dev stack must be down: both use the same fixed subnet. |
| Docker stack up/down | `make docker-run` / `make docker-down` | Builds image and starts `api-1`, `api-2`, `nginx` on `:8080` (`--wait`). `make docker-run-obs` enables the `obs` profile. |
| Full stack smoke test | `make docker-run && bash test/e2e/smoke.sh` | Requires Bash >= 5, `curl`, `jq`, `docker compose` (~3 min). Ends with APIs stopped; clean up with `make docker-down`. |
| Codegen & DB | `make mocks`, `make sqlc`, `make migrate-up`, `make migrate-down`, `make migrate-new name=<n>`, `make seed`, `make deps-up` | Run `make sqlc` after editing `internal/infra/database/queries/`; never edit `sqlc/` by hand. Every seed file must be safe to run again (`ON CONFLICT DO NOTHING`). |
| Local port clash | `POSTGRES_PORT=5452 make docker-run` | Use when another Postgres holds host port 5432. |
| Benchmarks | `make bench-up`, `make bench-seed BENCH_SCALE=0.1`, `make bench-sql [SQL=test/load/write-cost.sql]`, `make load SCENARIO=<name> [MODE=hot]`, `make bench-down` | Own compose project `gofloat-bench` with the obs profile and `pg_stat_statements`. Method and results in `docs/benchmarks.md`. The dev and e2e stacks must be down (same fixed subnet). |

---

## 4. Coding Conventions & Patterns

### Owner's Rules (from code review; follow them before any default habit)
1. **Simple and flat.** No wrappers, generic frameworks or layers that only forward a call. A route is exactly `routes.Mount` -> `Require(permission)` -> handler -> `in.Parse(r)` -> service -> repository -> `out.Send(w)`. If a reader needs to open more than these files to follow a request, it is too complex.
2. **One place per kind of code:**
   - `webserver/routes/routes.go`: the only exported function is `routes.Mount(routes.Handlers{...})`; one unexported function per resource lists its paths, methods and permissions. `cmd/api`, the route guard test and the integration tests all mount routes through it.
   - `webserver/handlers/`: only route handlers, one file per resource (`facilities.go`, `vessels.go`), exported methods (`List`, `Get`, `Create`...). No helpers, no route registration.
   - `webserver/httpx/`: the shared HTTP helpers (`Handle`, `Decode`, `Validate`, `ParseQuery`, `IfMatch`, `JSON`, problem writers).
   - `internal/dto/`: request and response types, one file per resource, plus shared pieces such as `location.go`.
   - `internal/service/`: business logic only. **Never** a repository, a store implementation or SQL in this package.
   - `internal/infra/database/repository/`: the Postgres repositories. `internal/infra/database/` keeps the store interfaces (`interfaces.go`), query and row types, `TxManager`, error sentinels, pool, migrations.
3. **Validation lives in the web layer (`dto`), not in services.** Field rules (required, ranges, formats, decimals, lengths) are Zog schemas on the request type. Services check only what needs data or state: visibility, uniqueness (through DB constraints), versions, lifecycle rules.
4. **Use Zog, not hand-made parsers.** Decode and validate through `httpx.Decode`, `httpx.ParseQuery` (Zog coerces query strings) and `httpx.Validate`. Never write preprocessors such as `parseJSONString` or re-parse JSON values by hand. Zog quirks seen so far: `Trim()` does not change a value during `Validate` (use a `\S` match for "not blank" and trim when mapping to the entity); a zero number skips its rules unless the field is `Required()`; struct-level `TestFunc` reports on the struct's own path.
5. **Semantic names.** Name a domain thing by what it is in the business, not a generic word: `Facility` (where cargo is received and handed over), not `Place`. When no name is clearly right, ask the owner with options before writing code.
6. **No dead or speculative code.** After a change, remove what nothing uses any more: types, constants, helpers, query files, `.gitkeep` files in folders that now hold code. Add nothing "for later". A small generic helper (for example `equalPtr`, `valueOr` in `internal/entity`) stays unexported where it is used until a second package needs it; prefer the standard library when it has the tool (`new(expr)`, `cmp.Or`, `slices`, `maps`).
7. **Follow the docs over your own choice.** `docs/decisions.md`, `docs/use-cases.md`, `docs/entities.md` and `docs/roles.md` are the owner's decisions. When an implementation choice conflicts with them, follow the doc (for example, UC-03 returns `deleted_by` to every reader). Record each new decision as a numbered `Q` row in `docs/decisions.md` and update the use cases it touches.
8. **Two views of a location (Q34).** Without `internal:read`, a vessel's location shows no coordinates and a `facility_code` only for a facility the caller may see (public or its own); otherwise `null`. The projection happens in the service through `entity.Location.ViewFor` / `entity.Vessel.ViewFor`, never in a handler. A hidden facility is `404 facility.not_found`, and in a location `422 location.facility_not_found`.
9. **Retry-safe `PUT` and `DELETE` (Q36).** nginx re-sends them once after a timeout, so recognise a repeat from the stored row: an identical location report is a `200` no-op before the `If-Match` check; the same `DELETE` from the client that made it answers `204` again.
10. **Authentication happens once, in the middleware.** `Authenticate` checks the key and puts the `Principal` in the context; nothing below it looks at keys again. Services take the `Principal` and never a `KeyStore`, never re-read the key snapshot, and never check a key's expiry or revocation mid-request (a key revoked during a request finishes that request). Do not add credential fields such as `CredentialExpiresAt` to `Principal` for that.
11. **Who sees what is decided in the service, never in a repository.** A repository takes plain filters (`owner *uuid.UUID`, nil = every owner) and the acting client's id (`by uuid.UUID`); it never receives a `Principal` and never calls `Role.Has`. The service turns the principal into the filter (for example `cargoScope(p)` for Q28 and `Facility.VisibleTo(p)` for Q34).
12. **A handler only parses, calls the service and sends.** No headers (`Cache-Control` and so on), no interfaces over the service for mocking: a handler holds the concrete `*service.X`, like every other handler. Headers a response needs go in its `dto` `Send`, and only when a doc asks for them.
13. **One way to read each kind of input.** Bodies go through `httpx.Decode` (or `httpx.DecodeOptional` for a body the client may leave out); there is no per-resource decode variant. A top-level `null` body is a `400 request.malformed` everywhere. Numbers are `*float64` checked with Zog rules (`atMostDecimals(n)` for decimals): no custom number types, no `UnmarshalJSON` and no second pass over the raw JSON to find nulls. In a `PATCH`, a missing or `null` field keeps the stored value, the same for every resource.
14. **Reuse shared pieces; never copy them under a resource's name.** Shared request rules live in `dto/location.go` (`LocationIn`, `locationSchema`, coordinate rules, `atMostDecimals`) and `dto/page.go` (`uuidRule`, `idPathSchema`, `pageCursor`, `keyOfCursor`). A new resource uses them as they are; when one needs a change, change the shared piece for everyone. A helper named after one resource but used by another (`vesselIDRule` for a cargo id) must be renamed to what it is.
15. **Export only for production code.** Do not export a function just so a test can call it (for example a logger core); test through the public API or the standard test tools (`zaptest/observer`, `httptest`).
16. **Review findings are not requirements.** A reviewer's "what if" (a key revoked during a lock wait, a float rounding of a 9th decimal) is not a reason to add code unless a doc in `docs/` asks for that behaviour. When a finding seems to need new behaviour, ask the owner and record the answer as a `Q` row first.

### Adding a Resource (the checklist the vessel wave followed)
1. Migration `up` + `down` in `internal/infra/database/migrations/`, queries in `queries/`, then `make sqlc`.
2. Entity and its pure rules in `internal/entity/<name>.go` (+ unit tests).
3. Store interface (+ query type) in `internal/infra/database/interfaces.go`; repository in `database/repository/<name>.go` mapping sqlc rows to entities and errors through `database.TranslateError`.
4. Service in `internal/service/<name>.go`: `WithTx`, row locks for writes, versions, visibility, error codes as `*apperr.Error`.
5. Request/response types in `internal/dto/<name>.go` (Zog schemas, `json` + `zog` tags with wire names).
6. Handler in `webserver/handlers/<name>.go`; routes in `routes/routes.go` (+ a field in `routes.Handlers`); wiring in `cmd/api/main.go`.
7. OpenAPI paths and schemas in `api/openapi.yaml`; demo seed if useful; docs (entities, use cases, decisions, roadmap).
8. Tests: entity and dto unit tests, repository and route integration tests (testcontainers + `httptest`), e2e through nginx.

### Go Style & Tooling
- **Imports:** Three groups enforced by `goimports`: stdlib, third-party, local (`github.com/mayckol/gofloat/...`).
- **Linters (`.golangci.yml`):** `standard` defaults plus `bodyclose`, `errorlint`, `misspell`, `noctx`. Always:
  - Use `%w` when wrapping errors and `errors.Is` / `errors.As` when inspecting them (`errorlint`).
  - Use context-aware network/HTTP APIs (`http.NewRequestWithContext`, `net.ListenConfig.Listen`, `net.Dialer.DialContext`) (`noctx`).
  - Close every `http.Response.Body` (`bodyclose`).
- **Modern Go idioms:** Prefer standard library primitives used throughout the repo: `cmp.Or`, `slices.Backward`, `slices.SortFunc`, `reflect.TypeFor`, `strings.SplitSeq`, `wg.Go`, `t.Context()`, `testing/synctest`.
- **Mocks:** Generated with `go.uber.org/mock/mockgen` (registered via `tool` in `go.mod`) via `make mocks`.

### Configuration (`configs/`)
- `configs.Load(getenv)` parses and validates all env vars through one Zog schema via a custom `envProvider`.
- Values are used **as-is** (no trimming, no case folding); unset or empty string takes the default.
- Validation error messages state **allowed values only** and **never echo the rejected value**.
- Every variable read by `configs.Load` or `configs.LoadDemo` (the demo UI's own schema) **must** be documented in `.env.example` with `# Allowed values:` and `# Default:` comment lines right above `NAME=...` (enforced by `configs/config_test.go`).
- Binaries (`cmd/api`, `cmd/worker`, `cmd/demo`) read only process environment variables, never `.env` files.

### Logging (`internal/infra/logger/`)
- Structured JSON via `zap` to `stdout` (`ts` in UTC `RFC3339Nano`, lowercase `level`, `msg`). Startup/fatal failures write one JSON line to `stderr` via `logger.NewStderr()` and exit with code `1`.
- Always obtain loggers with `logger.FromContext(ctx)` — it dynamically appends `trace_id` and `span_id` whenever `ctx` carries a valid OpenTelemetry span context.
- Enrich per-request loggers via `logger.With(ctx, ...)`; populate caller identity via `logger.IdentityFromContext(ctx).Set(client, role, keyID)` (a per-request, single-goroutine mutable carrier read by `AccessLog` on exit).
- Health probes (`/livez`, `/readyz`) emit access logs at `debug` level; all other paths emit at `info`.

### Error-Handling Architecture (`pkg/apperr/` & `internal/infra/webserver/httpx/`)
- **Layer sentinels:**
  - `pkg/apperr` defines shared kinds: `ErrNotFound` (404), `ErrConflict` (409), `ErrValidation` (422), `ErrPreconditionFailed` (412), `ErrUnavailable` (503), `ErrUnauthenticated` (401), `ErrForbidden` (403), `ErrInProgress` (409 `request.in_progress` with `Retry-After`).
  - Domain/service errors use `*apperr.Error{Kind, Code, Detail, Fields}` (`Unwrap()` returns `Kind`).
  - Repositories translate `pgx`/`pgconn` errors into `database.Err*` sentinels; services map those to `*apperr.Error` codes (`database.IsConstraint` tells two unique keys of one table apart).
- **Handler adapter (`httpx.Handle`):**
  - Handlers have signature `func(w http.ResponseWriter, r *http.Request) error`.
  - Classification rules run in deterministic order:
    1. `errors.Is(context.Cause(r.Context()), httpx.ErrShuttingDown)` -> `503 server.shutting_down`
    2. Request deadline exceeded (`os.ErrDeadlineExceeded` or `ctx.Deadline()` passed) -> `503 request.timeout`
    3. `*apperr.Error` (uses its `Kind`, overriding default `Code`/`Detail`/`Fields`) or bare `apperr.Err*` sentinel (checked against ordered slice `kindProblems`, returning generic fixed detail — never `err.Error()`)
    4. `*httpx.HTTPError` (HTTP-layer errors such as `400 request.malformed`, `413 request.too_large`)
    5. Fallback -> `500 internal` with `"An internal error occurred."`
  - **Response shape:** RFC 9457 `application/problem+json`:
    ```json
    {"type":"about:blank","title":"...","status":422,"detail":"...","code":"...","request_id":"..."}
    ```
    Only `422` includes `"errors": [{"field":"...","message":"..."}]` (always `[]`, never `null`).
  - **Automatic headers:** `401` sets `WWW-Authenticate: ApiKey realm="gofloat"`; `503` sets `Retry-After: 1` (nginx `429` also sets `Retry-After: 1`).
  - **Logging errors:** `Handle` logs 5xx errors once at `error` with the underlying cause; 4xx errors are not logged at `error`; `LoadShed` 503s log nothing to avoid log amplification. Errors returned after response writing has started are logged only.
- **Request decoding (`httpx.Decode`):**
  - Request DTOs implement `httpx.RequestBody` (`Schema() *z.StructSchema`) and **must** use matching `json:"..."` and `zog:"..."` struct tags so error field paths always use JSON wire names.
  - Uses `DisallowUnknownFields()` and rejects trailing tokens/second JSON values.
  - `MaxBytesError` -> `413 request.too_large`; malformed/empty/unknown field/wrong top-level type -> `400 request.malformed`; wrong JSON field type or Zog validation issue -> `422 validation.failed` with deterministically sorted `errors[]` and **no rejected values echoed**.
- **Route shape (`internal/dto`):** every route is `Require(permission)` -> handler -> `in.Parse(r)` -> service -> `out.Send(w)`, and nothing else. A request type implements `dto.In` (`Parse` reads the path, query or body and validates it with its Zog schema, through `httpx.Validate`, `httpx.ParseQuery` or `httpx.Decode`, then `httpx.IfMatch` when the write needs it); a response type implements `dto.Out` (`Send` calls `httpx.JSON`). A handler returns every error unchanged; `httpx.Handle` answers it. See `internal/infra/webserver/routes/routes.go`, `internal/infra/webserver/handlers/facilities.go` and `internal/dto/facility.go`.
- **`If-Match` (`httpx.IfMatch`):** missing -> `428 precondition.required`; not one quoted version, or stale -> `412 precondition.failed`. It is read after the body is validated, as the request pipeline orders them.
- **Success responses (`httpx.JSON`):**
  - Buffers JSON encoding in memory before setting headers (`Content-Type: application/json`, optional quoted `ETag` from `Version`, optional `Location`) and writing status, so encoding failures still return a clean `500`.
- **ResponseWriter wrappers:** Any custom `http.ResponseWriter` wrapper **must** implement `Unwrap() http.ResponseWriter` so `http.ResponseController` (used by `Timeout` to set read deadlines) can reach the real connection.

### Testing Conventions
- Use `testify/require` for preconditions/setup and `testify/assert` for assertions; prefer table-driven tests (`t.Run`).
- Use `go.uber.org/zap/zaptest/observer` to assert structured log output.
- Use `testing/synctest` for deterministic clock/timeout tests (e.g., `internal/infra/lifecycle/lifecycle_test.go`).
- Separate tests by build tag: untagged (fast unit tests), `//go:build integration` (sockets, binaries via `internal/testbin`, real Postgres via `testcontainers-go`, `internal/testdb`), `//go:build e2e` (the e2e stack, demo keys from `.env.example`).
- Each test must be able to fail for a real bug: assert status, code, headers and the stored state, not only "no error". Check a new spec check or guard actually fails once (break it on purpose, then restore).
- `deploy/nginx/errorpages_test.go` parses `deploy/nginx/default.conf` directly to guarantee nginx error pages match `httpx.WriteProblem` / `httpx.Handle` exactly.

---

## 5. Strict Guardrails for AI Agents

### Security & Information Leakage
1. **NEVER** echo rejected client input values or invalid environment variable values in validation/config error messages.
2. **NEVER** leak internal error text, stack traces, SQL errors, or upstream IPs/ports into HTTP responses. `500` responses must always use the generic detail; nginx error pages may interpolate `$req_id` and no other variable.
3. **NEVER** log API key secrets or put them in URLs, rate-limit keys, or metrics. Only `key_id`, `client`, and `role` may appear in logs.
4. **NEVER** expose `/metrics` through nginx (`deny all`) or publish host ports on `api-1`/`api-2`/`demo` in `docker-compose.yml`.
5. **NEVER** read `.env` files from Go application code (`cmd/api`, `cmd/worker`) and never commit `.env` or real secrets.
6. **NEVER** run containers as root or switch away from distroless without explicit approval; keep `HEALTHCHECK` in exec form (`["CMD", "/api", "healthcheck"]`).

### Architecture, HTTP & Resilience Invariants
7. **NEVER** violate layer boundaries: `pkg/apperr`, `internal/entity`, `internal/service`, and `internal/infra/database` must not depend on `internal/infra/webserver` or map HTTP status codes. `internal/dto` may import `httpx`; `httpx` must never import `dto`, `handlers` or `routes`.
8. **NEVER** reorder middleware lightly: `Recover` must stay outermost; `/livez` and `/readyz` must stay outside `Timeout`, `BodyLimit`, `LoadShed`, and authentication.
9. **NEVER** set `http.Server.ReadTimeout` or `WriteTimeout` in `internal/infra/webserver/server.go` (slow bodies are bounded by per-request read deadlines in `Timeout`; `WriteTimeout` would cut valid slow responses).
10. **NEVER** write a `http.ResponseWriter` wrapper without `Unwrap() http.ResponseWriter`.
11. **NEVER** add `resolve`, `resolver`, `http_5xx`, or `non_idempotent` to `deploy/nginx/default.conf`. Keep static upstream IPs (`10.77.13.11`, `10.77.13.12`, demo `10.77.13.13`) synchronized with `docker-compose.yml`.
12. **NEVER** let `lifecycle.DefaultDeadlines` (`Drain + Grace + Closers`) exceed Compose `stop_grace_period` (`20s`), and keep `safeRequestID` regex (`^[A-Za-z0-9._-]{1,64}$`) identical in both `middleware/requestid.go` and `deploy/nginx/default.conf`.
13. **NEVER** change `httpx.WriteProblem` payload keys/status headers without updating `deploy/nginx/default.conf` (and vice versa); `deploy/nginx/errorpages_test.go` enforces parity.

### Domain & Database Invariants (Wave 1.4+ / Phase 2)
14. **NEVER** hard-delete business data: vessels are soft-deleted (`deleted_at`, `deleted_by`), cargoes close as `delivered` or `cancelled`, and `tracking_entries`/`vessel_positions` are append-only (enforced by DB triggers rejecting `UPDATE`, `DELETE`, `TRUNCATE`).
15. **NEVER** generate IDs in the database or use non-UTC timestamps: IDs are application-generated UUIDv7; timestamps are UTC `timestamptz` / RFC 3339.
16. **NEVER** add a schema migration without a working `down` migration.
17. **NEVER** add a non-exempt route under `/api/v1` without `Require(permission)`, or outside `routes.Mount`: `routeguard_test.go` walks the router `routes.Mount` builds.

### Scope, Dependencies & Verification
18. **NEVER** add dependencies from future waves prematurely (follow `docs/roadmap.md`) or leave `go.mod`/`go.sum` untidy.
19. **NEVER** replace real `Makefile` targets with placeholder echoes, commit generated artifacts (`bin/`, `coverage.out`).
20. **ALWAYS** update `.env.example` (with `# Allowed values:` and `# Default:`) whenever adding or modifying an environment variable in `configs/config.go`.
21. **ALWAYS** verify changes before concluding:
    - Run `make lint`, `go mod tidy -diff`, `make test-unit`, `make test-integration`, and `make build`.
    - When modifying `Dockerfile`, `docker-compose.yml`, `deploy/nginx/`, `cmd/`, or `internal/infra/lifecycle/`, also run `make docker-run && bash test/e2e/smoke.sh && make docker-down`.
    - When modifying routes, handlers, dto, services or `api/openapi.yaml`, also run the e2e tests (section 3) and `make cover` (80% minimum).
22. **NEVER** commit with `Co-Authored-By` or session trailers, and never push or open a pull request unless the owner asks.
