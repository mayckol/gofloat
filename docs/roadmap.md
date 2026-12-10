# gofloat: Roadmap

Logistics API for a company that ships cargo on vessels: cargoes, vessels and the movement history of each cargo.
Built in Go, on PostgreSQL and Kafka, run with Docker.

Status: **Waves 0.1 to 3.3 implemented**; the Phase 0 items the owner dropped are marked (Q39). Each wave ended with a review gate: the owner reviewed and validated it before the next wave started.

---

## How to read this file

| Phase | Goal | Output |
|---|---|---|
| 0 | Specify | Requirements, use cases and diagrams in `docs/` |
| 1 | Bootstrap | A running, observable, tested skeleton with no business logic |
| 2 | Features | Vessels, cargoes, tracking, idempotency, events, in waves |
| 3 | Delivery | README, coverage gate, load checks |

Rules for every wave:

- One wave is one pull request. It must build, pass lint, and pass unit + integration tests before review.
- Each wave lists its **Done when** checks. The owner runs them at the review gate.
- Nothing from a later wave starts before the current gate is approved.
- Rollback for any wave: revert its pull request. The project has no feature flags; each migration ships with a working `down`.
- The compose file grows wave by wave: each wave adds only the services it needs.

---

## Decisions

All decisions, conventions and assumptions behind this roadmap live in [`decisions.md`](decisions.md), together with the information the challenge did not give us and the gaps found in its requirements. Waves refer to them by ID (Q1…, A1…).

---

## Phase 0: Specification

Output: Markdown + HTML diagrams in `docs/`. Diagrams are made with **archify** (standalone HTML with dark and light themes, exportable to SVG). A Mermaid copy of the ERD and of the status-change sequence also goes in the README (Wave 3.1).

### Wave 0.1: Requirements, roles, entities and use cases
- [x] `docs/requirements.md`: FR-01…FR-33 (each with source and "worst case if it breaks"), validation rules per field, NFR-01…NFR-26 (each with how it is checked)
- [x] `docs/roles.md`: five API roles (viewer, tracker, operator, fleet_admin, admin) with the permission matrix, plus outbox relay, event consumer, maintenance job, platform team (purpose, can, cannot)
- [x] `docs/entities.md`: Vessel, VesselPosition, Cargo, TrackingEntry, CargoEvent, OutboxMessage, IdempotencyKey, Port (now Facility), ApiClient, ApiKey (purpose, fields, rules, lifecycle, who writes)
- [x] `docs/use-cases.md`: UC-01…UC-12 (actor, preconditions, main flow, alternate and error flows with HTTP codes) + traceability FR → UC
- [ ] ~~`docs/test-cases.md`: for each FR, the test cases and the bug each one would catch~~ dropped (Q39)
- [ ] ~~`docs/api.md`: endpoint table (draft of the OpenAPI spec)~~ dropped (Q39)

**Done when:** every FR has at least one use case and a "worst case if this breaks" line; every use case lists its error flows and HTTP codes. (The test-case document was dropped, Q39.)

### Wave 0.2: Diagrams (archify)
- [ ] ~~`docs/assets/diagrams/context.html`: system context (client → nginx → api-1/api-2 → Postgres; worker → Postgres / Kafka)~~ dropped (Q39)
- [ ] ~~`docs/assets/diagrams/erd.html`: facilities, api_clients, api_keys, vessels, vessel_positions, cargoes, tracking_entries, idempotency_keys, outbox, cargo_events~~ dropped (Q39)
- [ ] ~~`docs/assets/diagrams/cargo-status.html`: state machine pending → in_transit → delivered, and pending → cancelled~~ dropped (Q39)
- [ ] ~~`docs/assets/diagrams/seq-status-change.html`: PATCH status → transaction (cargo + tracking + outbox) → relay → Kafka → consumer → cargo_events~~ dropped (Q39)
- [ ] ~~`docs/assets/diagrams/seq-idempotent-post.html`: first request, concurrent duplicate (waits, then 409), replay, body mismatch, expired key~~ dropped (Q39)
- [ ] ~~`docs/assets/diagrams/deployment.html`: compose services, profiles, ports, networks, health dependencies~~ dropped (Q39)
- [x] `docs/assets/diagrams/auth-request-flow.html` and `auth-key-lifecycle.html`: how a request is authenticated and authorized; the stages of an API key
- [ ] ~~`docs/index.md` linking all Phase 0 documents~~ dropped (Q39)

**Done when:** the auth diagrams match [`decisions.md`](decisions.md). (The six other diagrams and `docs/index.md` were dropped, Q39.)

---

## Phase 1: Bootstrap (no business logic)

### Wave 1.1: Layout, config, logging, test tooling
- [x] Fix the module path to `github.com/mayckol/gofloat` (drop `.git`); remove the `cmd/gofloat` stub
- [x] Folder structure (empty folders get a `.gitkeep`). Layered as the challenge asks (handlers, services, repositories, models), following the common Go API layout (`cmd/`, `configs/`, `internal/{entity,dto,infra}`, `pkg/`), see Q31:
  ```
  cmd/api/                          # HTTP server (+ `healthcheck`, client/key CLI)
  cmd/worker/                       # outbox relay + Kafka consumer + cleanup jobs
  configs/                          # env parsing + validation
  internal/entity/                  # MODELS: structs + domain rules, no I/O (vessel, cargo, tracking, facility, api key, role, principal)
  internal/dto/                     # JSON request/response shapes, location, page, problem
  internal/service/                 # SERVICES: business logic; depends only on the repository interfaces
  internal/service/mocks/           # service mocks for handler tests
  internal/infra/database/          # interfaces.go (every repository interface + TxManager), pool, transactions, error sentinels, migrations
  internal/infra/database/repository/  # REPOSITORIES: the Postgres implementations of interfaces.go (sqlc rows -> internal/entity)
  internal/infra/database/mocks/    # mockgen output of interfaces.go
  internal/infra/database/migrations/  # golang-migrate SQL, embedded in the binary
  internal/infra/database/queries/  # sqlc input
  internal/infra/database/seed/     # demo data only (demo clients, keys, facility, vessels, cargoes): never run by migrations or a production boot
  internal/infra/database/sqlc/     # sqlc output (generated)
  internal/infra/webserver/         # HANDLERS: server.go (chi router, /livez, /readyz), health.go
  internal/infra/webserver/routes/      # routes.go: each path and method -> Require(permission) -> handler
  internal/infra/webserver/routes/      # routes.Mount: each path and method -> Require(permission) -> handler
  internal/infra/webserver/handlers/    # route handlers: facilities.go, vessels.go (parse -> service -> send)
  internal/infra/webserver/httpx/       # Handle adapter, problem+json writer, Decode, IfMatch, JSON responder
  internal/infra/webserver/middleware/  # recover, request id, access log, timeout, body limit, load shed, auth, require
  internal/infra/messaging/         # Kafka client, outbox relay, consumer
  internal/infra/logger/            # zap + request context
  internal/infra/telemetry/         # OpenTelemetry traces + metrics
  internal/infra/lifecycle/         # graceful shutdown shared by api and worker
  internal/testbin/                 # builds the binaries for integration tests
  pkg/apperr/                       # shared error kinds and *apperr.Error
  pkg/entity/                       # UUIDv7 ID type
  deploy/                           # nginx, prometheus, grafana, otel config
  test/e2e/  test/load/  test/http/ # e2e tests, k6, *.http files for trying endpoints by hand
  api/openapi.yaml
  ```
  A request flows handler → service → `database.XRepository` interface ← Postgres implementation.
- [x] `.env.example` (all variables documented); `.env` stays ignored
- [x] Config: Zog (`github.com/Oudwins/zog`) parsing and validation at startup; the process exits on a bad config
- [x] Logging: `zap` JSON logger; request-scoped logger in `context` with `request_id`, `client`, `role`, `key_id`, `trace_id`, `span_id`
- [x] Test tooling: `testify`, `go.uber.org/mock` (mockgen); `testcontainers-go` arrives in Wave 1.4; build tags `integration` and `e2e`
- [x] `Makefile`: `build`, `run`, `lint`, `fmt`, `test`, `test-unit`, `test-integration`, `test-e2e`, `cover`, `sqlc`, `mocks`, `migrate-up/down/new`, `seed`, `deps-up` (Postgres + Kafka only, for running the API locally), `docker-run`, `docker-run-obs`, `docker-down`
- [x] `golangci-lint` config

**Done when:** `make build lint test-unit` passes; a bad env value makes the process exit with a clear error.

### Wave 1.2: HTTP server, errors, health, graceful shutdown
- [x] chi router under `/api/v1`; `/livez`; `/readyz` built from a check registry: each process registers only what it uses (empty for now; Postgres added in 1.4; the worker registers Postgres + Kafka in 2.5)
- [x] `api healthcheck` subcommand (calls `/livez`, for distroless containers)
- [x] Middleware: recover (problem+json) → request id → access log (puts a mutable identity carrier in the context, filled by authentication in 1.6) → timeout → body limit → load shed. Authentication and permissions arrive in Wave 1.6
- [x] Error handling as in [`decisions.md` → "Error handling across layers"](decisions.md#error-handling-across-layers): `pkg/apperr`, `Handle(fn)` adapter, `writeProblem` with the kind → status lookup map, `r.NotFound` / `r.MethodNotAllowed`, `Decode` helper, `JSON` helper (sets `ETag` / `Location` when given)
- [x] Graceful shutdown: one shared helper for api and worker (`errgroup` + `signal.NotifyContext`): mark not ready → `server.Shutdown` with a 15 s deadline → cancel what is left → close pools

**Done when:** unit tests show every error kind maps to its status and problem body, an unknown error becomes a generic `500`, a slow in-flight request finishes during SIGTERM, and a request past the deadline is cancelled.

### Wave 1.3: Docker, compose skeleton, nginx
- [x] Multi-stage `Dockerfile` (build → distroless, non-root); one image, entrypoints `api`, `worker`, `healthcheck`
- [x] `docker-compose.yml`: nginx (:8080) → `api-1`, `api-2`; health checks via `api healthcheck`; `stop_grace_period: 20s`; `SHUTDOWN_DRAIN_DELAY: 3s` on `api-1` and `api-2`; fixed subnet with fixed `ipv4_address` values for `api-1` and `api-2`
- [x] nginx: static upstream (names resolved once at startup, no `resolve`) with passive health (`max_fails=1 fail_timeout=5s`, `proxy_next_upstream error timeout`), two `limit_req` zones (per `key_id`, extracted from `X-API-Key` by a `map` regex so the secret never reaches nginx logs, + per IP; status 429), `client_max_body_size`, timeouts, `X-Request-ID` passthrough, `deny` on `/metrics`, `error_page` 413/429/502/503/504 → `application/problem+json` (with `Retry-After` on 429)
- [x] `make docker-run` brings the stack up; `http://localhost:8080/livez` returns 200

**Done when:** a cold `make docker-run` works with one command; an oversized body and a burst of requests both return problem+json from nginx; stopping `api-1` under traffic sends requests to `api-2` with no client errors beyond the requests in flight.

### Wave 1.4: Database
- [x] Postgres added to compose and `deps-up`; `pgxpool` with pool size and timeouts taken from env; the API registers Postgres in `/readyz`
- [x] golang-migrate + an empty baseline migration; one-shot `migrate` service, then a one-shot `seed` service (no-op until 1.6), started only by the dev compose file; the APIs depend on both completing
- [x] `sqlc.yaml` (pgx/v5 driver, input `internal/infra/database/queries`, output `internal/infra/database/sqlc`); migrations embedded with `//go:embed`
- [x] Transaction helper (`WithTx(ctx, fn)`); repository error translation (`database.Err*` sentinels from pgx errors)
- [x] sqlc override mapping `numeric(9,6)` coordinates to `float64`, with one integration test proving the round trip
- [x] testcontainers Postgres helper (Wave 1.4 also adds the `testcontainers-go` dependency): one container per package; each test gets a fresh schema (dropped afterwards, never cleaned by deleting rows)

**Done when:** `make migrate-up` works against compose; an integration test runs a migration up/down round trip; integration tests show a unique and an FK violation come back as `database.ErrUniqueViolation` / `database.ErrFKViolation`.

### Wave 1.5: Instrumentation and telemetry
- [x] OpenTelemetry SDK: traces (OTLP → Jaeger) and metrics (Prometheus exporter on `/metrics` on an internal port, in both api and worker)
- [x] `otelhttp` middleware on chi (after request id), `otelpgx` on the pool
- [x] RED metrics per route; `http_rejected_total{reason}` for load shed, timeouts and auth
- [x] Compose profile `obs`: Jaeger, Prometheus (scrapes `api-1`, `api-2` and, from 2.4, the worker directly), Grafana with provisioned datasources and an "API overview" dashboard
- [x] Telemetry exporters fail quietly when the `obs` profile is off

**Done when:** with `make docker-run-obs`, one request shows up as a trace in Jaeger and on the Grafana dashboard; without the profile, the API runs with no errors in its logs.

### Wave 1.6: Clients, keys, roles
- [x] Migrations: `api_role` enum, `api_clients`, `api_keys` with `updated_at` and `last_used_at` (see [`entities.md`](entities.md#apiclient))
- [x] Seams (Q25): `Authenticator` → `Principal{Kind, ID, Name, Role, CredentialID}` and `KeyStore.Lookup`; authorization reads only the `Principal`
- [x] CLI subcommands in the `api` binary: `client create`, `client disable --by`, `key create` (prints the key once), `key revoke --by`; run through `make` targets (`make client-create`, `make key-create`, …) that call `docker compose exec api-1 /api …`
- [x] Key snapshot loader: one goroutine in the shutdown `errgroup`; loads live keys every `AUTH_REFRESH_INTERVAL` (env, default 10 s; 200 ms in `docker-compose.test.yml`) into an immutable map swapped through `atomic.Pointer`; first load must succeed before `/readyz` is ready; a snapshot older than `AUTH_MAX_SNAPSHOT_AGE` (5 min) turns `/readyz` not ready; failures keep the last snapshot and update `auth_key_refresh_errors_total` / `auth_key_snapshot_age_seconds`
- [x] `Authenticate` middleware (router-wide on `/api/v1`): format + CRC32 checksum check (no lookup if wrong) → map lookup → SHA-256 + constant-time compare, also for unknown key ids → expiry; `X-API-Key-Expires-At` within 14 days of expiry; `last_used_at` batched in the background; yields `Principal{Kind, ID, Name, Role, CredentialID}` and fills the access-log carrier; one generic `401` + `WWW-Authenticate`
- [x] `Require(permission)` per route with the role → permission lookup map (Q22); `403 auth.forbidden`
- [x] Route guard test: `chi.Walk` fails if any route except `/livez`, `/readyz`, `/docs` lacks `Require`
- [x] Seed: one demo client per role with fixed demo keys (`gf_test_…`), documented in `.env.example`; dev/demo only, never part of migrations or a production boot (NFR-15). The seed runs on every `make docker-run` against a database that persists, so every seed file must be safe to run again (for example `ON CONFLICT DO NOTHING`); one that is not makes the second `make docker-run` fail, and the APIs never start
- [x] The Done-when checks run as integration tests (testcontainers Postgres + `httptest.Server`, refresh interval 200 ms); full compose e2e arrives with `docker-compose.test.yml` in 2.1
- [x] OpenAPI: `X-API-Key` in `components.securitySchemes`; `401` and `403` on every operation

**Done when:** an expired key gets 401 at once; a revoked key gets 401 within one refresh interval; a `viewer` write gets 403; 1,000 requests with random key ids cause no database queries; with Postgres stopped, a bad key still gets 401; an unauthenticated request to an unknown `/api/v1` path gets 401, not 404; the access log shows client, role and `key_id`; a key with a wrong checksum is rejected without a lookup; with Postgres down longer than 5 min the replica reports not ready.

---

## Phase 2: Features

Each wave includes: migration (with `down`), sqlc queries, repository (integration tests), service (unit tests with mocks), handler (unit tests with `httptest`), its section of `api/openapi.yaml`, and e2e happy + error paths. sqlc's generated types (for example `db.CargoStatus`) are mapped to domain types inside the repository; they never leave it. Services own transactions (`WithTx`); handlers never open one. Every new route declares its permission with `Require` (Q22); the route guard test from 1.6 enforces it.

### Wave 2.0: Facilities (first feature of Phase 2)
- [x] Migration with down: `facility_kind` enum and `facilities` as in [`entities.md`](entities.md#facility) (Q21), plus about 20 real seaports inserted by the same migration
- [x] Permissions: `ports:read` renamed `facilities:read`; new `facilities:write` for `fleet_admin` and `admin`, and `internal:read` for `tracker`, `fleet_admin` and `admin` (moved here from 2.1: facility visibility needs it), in the role map; the route guard test still passes
- [x] `GET /api/v1/facilities` (sorted by code, cursor pagination, filter `kind`, `?include_inactive=true`) and `GET /api/v1/facilities/{code}`; a client sees public facilities and its own private ones, `internal:read` sees all, another client's private facility is `404`
- [x] `POST /api/v1/facilities`, `PATCH /api/v1/facilities/{code}` (name, kind, coordinates; `If-Match` required), `POST /api/v1/facilities/{code}/deactivate` and `/reactivate` (`If-Match`, no-op when already in that state) (UC-15); `created_by` / `updated_by` / `deactivated_by` from the `Principal`
- [x] A facility lookup the later waves reuse for `location.facility_code`: unknown or not visible → `422 location.facility_not_found`, deactivated → `422 location.facility_inactive`
- [x] Demo private facilities in `internal/infra/database/seed` (one warehouse owned by a demo `operator` client), safe to run again
- [x] OpenAPI: the facilities schemas and routes with `401`, `403`, `404`, `409`, `412`, `422`, `428`

**Done when:** a `fleet_admin` key adds a warehouse owned by client A, edits it and deactivates it; client A's `viewer` sees it and client B's gets `404`; a `viewer` key gets `403` on `POST /facilities`; a second facility with the same code gets `409`; the lookup returns `facility_not_found` for client B and `facility_inactive` after deactivation. Tests run as integration tests (testcontainers Postgres + `httptest.Server`), as in Wave 1.6.

### Wave 2.1: Vessels, position log, contract and e2e setup
- [x] Migrations:
  - `vessels` (id, name, capacity_tonnes > 0, latitude, longitude, facility_code FK, version, created_at, updated_at, created_by, updated_by, deleted_at, deleted_by) with the A6 CHECKs; UNIQUE index on `lower(name) WHERE deleted_at IS NULL`; index `(created_at, id) WHERE deleted_at IS NULL`
  - `vessel_positions` (id, vessel_id FK `ON DELETE RESTRICT`, latitude, longitude NOT NULL, facility_code FK, recorded_at, corrects_id, note, created_by); index `(vessel_id, recorded_at, id)`; UNIQUE `(corrects_id) WHERE corrects_id IS NOT NULL`; triggers rejecting UPDATE/DELETE/TRUNCATE
  - Coordinates are `numeric(9,6)`: Postgres rounds a 7th decimal with no error (1.2345678 is stored as 1.234568), so request validation rejects more than 6 decimals (A6) before a value reaches the database
- [x] `POST/GET/GET{id}/PATCH/DELETE /api/v1/vessels` (PATCH: name and capacity only); `PUT /api/v1/vessels/{id}/location` (Q24, `If-Match` optional); pagination; `ETag`; `If-Match` required on PATCH/DELETE; DELETE is a soft delete (A3); `GET /vessels?include_deleted=true`; `POST /vessels/{id}/positions/{position_id}/correction` (UC-14); every write sets `created_by` / `updated_by` from the `Principal` (Q27)
- [x] Vessel create and every location change insert one `vessel_positions` row in the same transaction; a facility-only location takes the facility's coordinates
- [x] `PUT` and `DELETE` handlers are safe to repeat: nginx re-sends them once after a send error or a read timeout (`proxy_next_upstream error timeout`); an identical location report changes nothing, and the same `DELETE` from the client that made it answers `204` again (Q36)
- [x] Permission `internal:read` (in the role map since 2.0, Q34): vessel reads without it return the location with `facility_code` only (or a `null` facility for at sea or a facility the client may not see), never coordinates. The projection happens in the service, and the OpenAPI schema marks latitude and longitude as optional
- [x] `internal/infra/database/seed/` demo vessels, applied by the compose `seed` service and by `make seed`
- [x] `docker-compose.test.yml` (API + Postgres, isolated ports and volumes; `make docker-test-up`, project `gofloat-test`, in-memory database, nginx on `127.0.0.1:18080`) + e2e harness (HTTP client through nginx, API key, helpers) + `kin-openapi` check of every e2e response against `api/openapi.yaml`
- [x] Coverage gate turned on (see Wave 3.1 for the rule)

**Done when:** CRUD works through nginx; a stale `If-Match` returns 412; a missing one returns 428; moving a vessel twice leaves 3 position rows (create + 2 moves); an unknown facility code returns 422; a port-only location stores the port's coordinates; every e2e response matches the spec; a deleted vessel is hidden from the list, still readable by id, refuses a new position, and its name can be reused; correcting the latest position moves the vessel; a `viewer` key reading a vessel gets no coordinates while a `fleet_admin` key gets them.

### Wave 2.2: Cargoes
- [x] Migration: `cargo_status` enum (`pending`, `in_transit`, `delivered`, `cancelled`); `cargoes` (id, description, weight_tonnes > 0, status, vessel_id FK `ON DELETE RESTRICT` NOT NULL, version, timestamps, created_by, updated_by, owner_client_id FK NOT NULL, origin and destination as `*_latitude`, `*_longitude`, `*_facility_code` with the A6 CHECKs (Q35)); indexes `(owner_client_id, created_at, id)`, `(owner_client_id, status, created_at, id)`, `(vessel_id, created_at, id)`, `(status, created_at, id)`, `(created_at, id)`, and partial `(vessel_id) INCLUDE (weight_tonnes) WHERE status IN ('pending', 'in_transit')` for the capacity check (see the index plan in [`entities.md`](entities.md#index-plan))
- [x] `POST /cargoes`, `GET /cargoes` (filter by status, vessel or both), `GET /cargoes/{id}`, `PATCH /cargoes/{id}` (description while pending or in transit, other fields only while pending). Origin and destination are required on create. The owner sees its own origin and destination with coordinates.
- [x] Confirm cargo writes after the Postgres transaction commits. Check capacity across all owners under the vessel lock on every A5 path. Vessel capacity PATCH accepts a decrease to exactly the active load and gives `422 vessel.capacity_below_load` when the decrease would put capacity below that load. Verify a booking immediately after successful cancellation can use the released capacity.
- [x] Deleting a vessel with `pending` or `in_transit` cargo returns 409 (`vessel.has_active_cargo`); a deleted vessel refuses new cargo and reassignment (`422 vessel.deleted`)
- [x] Owner filter (Q28): cargo create sets `owner_client_id` from the `Principal`; the service turns the principal into an owner filter (`owner_client_id = $client`, none with `cargoes:all`) that every cargo query applies; another client's cargo returns 404. 2.3 tracking routes use the same filter
- [x] `POST /cargoes/{id}/cancel` (UC-13) takes the current `If-Match` and applies only to `pending` cargo. Wave 2.2 accepts no cancellation reason (D-0016). Wave 2.3 adds the cancellation tracking entry and outbox row.
- [x] Publish the five cargo operations and vessel active-load errors in [OpenAPI](../api/openapi.yaml), including owner scope, location snapshots, pagination and conditional headers.

**Done when:** creating cargo on a missing vessel returns 422; going over capacity returns 422 (also when two concurrent creates would together exceed it); reassigning or changing the weight of non-pending cargo returns 409. An `operator` key of client A gets 404 for client B's cargo on get, edit and cancel, and doesn't see it in lists; a `tracker` key sees both.

### Wave 2.3: Tracking, status changes, outbox write
- [x] Migrations:
  - `tracking_entries` (id, cargo_id FK, vessel_id FK `ON DELETE RESTRICT`, latitude, longitude, facility_code FK, status_at_time, source `created|manual|status_change|correction`, visibility `internal|customer` (Q34), note, recorded_at, corrects_id, created_by); indexes `(cargo_id, recorded_at, id)` and UNIQUE `(corrects_id) WHERE corrects_id IS NOT NULL`; triggers rejecting UPDATE/DELETE/TRUNCATE; CHECK that `manual` and `correction` entries have a location
  - `outbox` (id bigserial, event_id uuid, aggregate_id, type, payload jsonb, created_at, published_at); partial index `WHERE published_at IS NULL`
- [x] Cargo creation writes a `created` tracking entry at the cargo's origin (back-fills 2.2); `delivered` writes its entry at the destination, `in_transit` at the vessel's location (Q35)
- [x] `PATCH /cargoes/{id}/status` with `If-Match`: in **one transaction**, check the transition, update the status, add a tracking entry, write an outbox row
- [x] `POST /cargoes/{id}/tracking` (409 `tracking.cargo_closed` on delivered or cancelled cargo); corrections with `corrects_id` + `note` (UC-14), each entry once; history marks corrected items with `corrected_by`
- [x] Cancel (from 2.2) now also writes its `status_change` tracking entry and outbox row
- [x] `GET /cargoes/{id}/tracking`: paginated, oldest first; returns the `UNION ALL` of the cargo's tracking entries and its vessel's positions recorded after its `in_transit` entry and before its `delivered` entry (no upper bound while still in transit; strictly after, so the position already on the status-change entry isn't repeated) (`source = vessel_position`). Both legs apply the cursor `(recorded_at, id) > (…)` and `LIMIT n+1` on their own index, and the repository merges them (NFR-13)
- [x] Customer view of the history for keys without `internal:read` (Q34): no coordinates; vessel positions replaced by `arrival` / `departure` items derived from consecutive positions whose `facility_code` changes (still paginated by cursor and served by the same indexes); only `customer` entries; a corrected entry shown only in its latest version; no `created_by`. `POST /cargoes/{id}/tracking` takes an optional `visibility` (owner-written entries are always `customer`)

**Done when:** pending→delivered returns 409; two concurrent status updates give one 200 and one 412; each status change leaves exactly one tracking row and one outbox row; the history can't be changed even with direct SQL; a manual entry without a location returns 422; moving a vessel that carries two in-transit cargoes adds exactly one row, and both histories show it, while its pending and delivered cargoes do not. An `operator` reading its own cargo's history sees arrivals at and departures from facilities, its own entries and platform entries marked `customer`, and no coordinates; a `tracker` sees the raw positions with coordinates and every entry.

### Wave 2.4: Idempotency (Postgres) + worker
- [x] Migration: `idempotency_keys` (client_id FK, method, path, key, request_hash, response_status, response_headers, response_body, created_at, expires_at); index `(expires_at)` for the cleanup job; UNIQUE `(client_id, method, path, key)`: the client, not the key, so retries survive a key rotation. `path` is the real request path (`/api/v1/cargoes/<id>/tracking`), never the route pattern. `request_hash` is SHA-256 of the raw body, so any byte change (whitespace included) counts as a different body
- [x] Check the Q16 partner question before implementation. Keep the two-route replay contract unless partners confirm stable references and agree to different retry behaviour. No partner answer changed it, so the two-route replay contract stands.
- [x] Applies only to `POST /cargoes` and `POST /cargoes/{id}/tracking` (Q16); every other route ignores the header (vessel and facility creation rely on their unique fields, status changes and cancellation on `If-Match` and the transition checks). The client generates one key per intended operation and reuses it with the same body on every retry. The header is optional; without it there is no idempotency. The **service** runs the flow inside its `WithTx`:
  1. Save the current lock timeout and apply `SET LOCAL lock_timeout = '2s'` for the key claim.
  2. Claim the key with `INSERT … ON CONFLICT … DO UPDATE … WHERE expires_at < now()`, so an expired row counts as absent and the request runs as new
  3. A concurrent duplicate waits on the unique index; past 2 s it gets `409 idempotency.in_progress` + `Retry-After`
  4. Restore the previous lock timeout as soon as the claim statement succeeds. A fresh key waiting on a vessel lock uses normal business contention handling.
  5. Live row with the same hash → replay the stored status, headers (`ETag`, `Location`) and body; different hash → `422 idempotency.key_reused`
  6. Fresh claim → do the work; last statement stores the serialised result; commit; only then does the handler write to the client
- [x] Only successful (2xx) results are stored: on 4xx/5xx the transaction rolls back and the key can be reused
- [x] `worker` service added to compose with a job that deletes expired rows (space only; correctness does not depend on it)
- [x] Worker pool sized on its own: compose sets the worker's `DB_MAX_CONNS` to 5 (`HTTP_MAX_IN_FLIGHT` does not apply to it), so 2 api replicas × 20 + worker replicas × 5 stays under Postgres's `max_connections` of 100. The active relay pins one of them for its lock, so the worker refuses to start below 2 (Q44); a standby borrows one only for each try of the lock

**Done when:** 10 parallel POSTs with the same key through nginx create exactly one cargo, and every response is either that cargo or a 409; two identical cargo bodies with different keys create two cargoes; a tracking POST retried with its key adds one entry; `POST /vessels` with an `Idempotency-Key` ignores it; a booking with a fresh key can wait more than 2 s on a vessel lock and succeed within its request deadline; killing the API mid-request leaves no key behind; a key used after expiry runs again, and its retry replays the new response.

### Wave 2.5: Events (relay → Kafka → consumer)
- [x] Kafka (KRaft) added to compose and `deps-up`; topic `cargo.status_changed` created at worker startup with 6 partitions (`KAFKA_TOPIC_PARTITIONS`, default 6), fixed from the start: adding partitions later moves cargo ids to other partitions and breaks per-cargo order during the move; consumer replicas beyond the partition count sit idle; `cargo_events` migration (event_id UNIQUE, cargo_id, old_status, new_status, occurred_at, received_at)
- [x] Relay in `cmd/worker`: holds the advisory lock on a pinned connection (re-acquired after a reconnect), reads in id order, produces with `franz-go` (key = cargo_id, idempotent producer), marks `published_at` after the ack
- [x] Consumer: consumer group; logs + inserts into `cargo_events` with `ON CONFLICT DO NOTHING`; commits the offset after the DB commit
  - A message that can never be processed (bad payload) → dead-letter topic
  - A DB error → retry with backoff, offset not committed
- [x] Trace context carried in Kafka headers; worker `/readyz` checks Postgres + Kafka
- [x] Measure outbox lag, consumer lag, and age since publication of the oldest event missing from the audit. Alert at 24 h with seven-day Kafka retention, and on missing worker telemetry.
- [x] In each cleanup batch, require both a publication older than `OUTBOX_RETENTION` (default 7 days) and a matching audit `event_id` in the deletion predicate (FR-37). Use the partial publication-time index and the unique audit event index.
- [x] Exercise the database side of the [audit recovery procedure](decisions.md#event-retention-and-recovery-q7-q8-q26) in `TestCleanupKeepsTheRecoveryCopyAndBackfillRestoresTheAudit`. Kafka is not involved: the test starts from an audit that misses one published event, as after the audit group's offset expired. Cleanup keeps the unpublished, young audited and old unaudited rows and deletes the old audited one. The backfill (`worker backfill-audit <outbox id>`) up to the last outbox id restores only the missing published event, with its original event ID and time, and leaves the unpublished one to the relay; running it again over the same range adds nothing. The recovered row is then eligible for the next cleanup batch.
- [x] Demo cargoes in `internal/infra/database/seed` (`004_demo_cargoes.sql`): one per status for the demo operator, with the tracking entries, vessel moves and unpublished outbox events the API would have written, so the worker publishes them at start-up and the consumer audits them; safe to run again

**Done when:** stopping Kafka, changing a status, then starting Kafka still delivers the event exactly once into `cargo_events`; restarting the relay after broker acknowledgement but before marking publication still leaves one audit row per event; two worker replicas preserve per-cargo order; one trace in Jaeger covers HTTP → outbox → Kafka → consumer.

---

## Phase 3: Delivery

### Wave 3.1: Documentation and coverage
- [x] `README.md` (links `docs/decisions.md`): local setup (`make deps-up && make run`) and Docker setup (database seeded automatically), `.env` reference, endpoint examples (curl, request + response), design decisions (summary of `docs/decisions.md`), Mermaid ERD + status-change sequence, units (tonnes), why cargo has no DELETE, the error-handling layers
- [x] Document committed booking and cancellation responses, 24 h replay on the two POST routes, and asynchronous status-event delivery in the README examples and sequence diagram.
- [x] OpenAPI complete; Swagger UI at `/docs`
- [x] `make cover`: runs unit + integration tests with `-coverpkg=./internal/...,./pkg/...,./configs/...`, excludes `internal/infra/database/sqlc` (generated), `mocks/` and `internal/testbin`, fails below 80%
- [x] Final run on a clean machine: `make docker-run && make test-e2e` (checked on fresh volumes: the e2e stack starts from an empty in-memory database)

**Done when:** every evaluation criterion of the challenge maps to a section of the README; `make cover` passes.

### Wave 3.2: Load and scale checks
- [x] k6 scenarios in `test/load/`: burst for one API key → 429 from nginx; overload → 503 + `Retry-After` from load shedding (both replicas stay in rotation)
- [x] Grafana panels: rejections, p95 latency, outbox lag, consumer lag, oldest published event missing from the audit (dashboards `API overview` and `Events`; screenshots in `docs/benchmarks.md`)
- [x] Compare equal-rate booking bursts across many vessels and on one busy vessel. Record write p95, vessel-lock waits and time to drain the burst in `docs/benchmarks.md`. Interpret against agreed write and freshness targets when available (see [ingestion review criteria](decisions.md#when-to-revisit-asynchronous-ingestion)).
- [x] Stop one API replica during load → no 5xx beyond the requests that were in flight
- [x] Index benchmark analysis as described in [`entities.md` → "Benchmark analysis"](entities.md#benchmark-analysis-after-implementation): `make bench-seed`, `EXPLAIN (ANALYZE, BUFFERS)` for every planned query, k6 with `pg_stat_statements`, unused indexes from `pg_stat_user_indexes`, write cost per optional index; results and keep/remove decisions in `docs/benchmarks.md`

**Done when:** the k6 report and Grafana screenshots are attached to the pull request; `docs/benchmarks.md` records a measured keep/remove decision for every index in the plan.

### Wave 3.3: Demo web UI
- [x] `cmd/demo` (Q45): one htmx page behind nginx at `/demo/`, a Leaflet map of facilities and vessels (ships bob, turn to their heading and glide to a new position with a wake; a cargo's voyage replays once), the vessel and cargo lists, a cargo's history as a timeline, sea conditions from the Open-Meteo Marine API
- [x] A role switcher (viewer, operator, tracker, fleet admin, admin): the demo calls the API with that role's demo key, kept server-side; the actions each role may take, with `If-Match` and `Idempotency-Key`, and the API's problems shown next to the form
- [x] Compose service with a fixed address and no host port, nginx `location /demo/`, smoke TC-25, screenshots in the README
- [x] A step-by-step walkthrough of the UI, by tour and by role: [`docs/demo-ui.md`](demo-ui.md)

**Done when:** `make docker-run` serves `http://localhost:8080/demo/`; a customer role's page holds no vessel coordinates and no page holds a key.

---

## Packages (planned)

| Purpose | Package |
|---|---|
| Router | `github.com/go-chi/chi/v5` |
| Postgres | `github.com/jackc/pgx/v5`, `sqlc` (codegen), `github.com/golang-migrate/migrate/v4` |
| Kafka | `github.com/twmb/franz-go` |
| Logging | `go.uber.org/zap` |
| Telemetry | `go.opentelemetry.io/otel`, `otelhttp`, `github.com/exaring/otelpgx`, Prometheus exporter |
| Config / validation | `github.com/Oudwins/zog` |
| IDs | `github.com/google/uuid` (v7) |
| Tests | `testify`, `go.uber.org/mock`, `testcontainers-go`, `github.com/getkin/kin-openapi`, k6 |
| Lint | `golangci-lint` |
