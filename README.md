# gofloat

A Go API for maritime logistics: vessels, the facilities where cargo is received and handed over,
cargo bookings with a status that only moves forward, an append-only movement history, and status
events delivered through Kafka into a permanent audit.

PostgreSQL holds the data, Kafka carries the events, OpenTelemetry covers traces and metrics, and
nginx sits in front of two stateless API replicas.

| Read next | For |
|---|---|
| [`docs/decisions.md`](docs/decisions.md) | Every design decision (Q1–Q45) and the assumptions behind them |
| [`docs/requirements.md`](docs/requirements.md) | Functional (FR) and non-functional (NFR) requirements |
| [`docs/entities.md`](docs/entities.md) | Every table, column and rule |
| [`docs/use-cases.md`](docs/use-cases.md), [`docs/roles.md`](docs/roles.md) | Flows and who may do what |
| [`docs/roadmap.md`](docs/roadmap.md) | How it was built, wave by wave |
| [`docs/benchmarks.md`](docs/benchmarks.md) | Load, failover, overload and index measurements, with a decision per index |
| `http://localhost:8080/docs` | Swagger UI on the OpenAPI 3.1 contract ([`api/openapi.yaml`](api/openapi.yaml)) |
| `http://localhost:8080/demo/` | The demo web UI: a map of vessels and facilities, cargo histories and every role's actions |

## Contents

1. [Quick start](#quick-start)
2. [Run it with Docker](#run-it-with-docker)
3. [Run it locally](#run-it-locally)
4. [Configuration](#configuration)
5. [Using the API](#using-the-api)
6. [Architecture](#architecture)
7. [Data model](#data-model)
8. [A status change, end to end](#a-status-change-end-to-end)
9. [Design decisions](#design-decisions)
10. [Errors](#errors)
11. [Tests](#tests)
12. [Where each challenge criterion is covered](#where-each-challenge-criterion-is-covered)

## Quick start

Everything runs in Docker; nothing else needs installing except `make` and `curl`.

**You need:** Docker with Compose v2 (Docker Desktop, or Docker Engine with the compose plugin), `make`, `git`
and `curl`. Free ports on `127.0.0.1`: `8080` (the API), `5432` (Postgres) and `9092` (Kafka).

1. Get the code:

   ```sh
   git clone https://github.com/mayckol/gofloat.git
   cd gofloat
   ```

2. Put the `.env` file in the `gofloat` folder (next to this README). Without one, copy the example:
   `cp .env.example .env`. Docker works with the defaults either way; `.env` matters for running without
   Docker and for overriding ports.

3. Start everything. The first run builds the image and pulls Postgres and Kafka, so it takes a few minutes:

   ```sh
   make docker-run
   ```

   It returns once every service is healthy: Postgres (migrated and seeded with demo data), Kafka, two API
   replicas, the worker, nginx on port `8080` and the demo web UI behind it.

4. Check it answers:

   ```sh
   curl -i localhost:8080/readyz          # 200 {"status":"ready"}
   ```

   Open <http://localhost:8080/docs> in a browser for the interactive API documentation (Swagger UI).

5. Call the API with a demo key. The seed creates one key per role; they are the
   `DEMO_*_API_KEY` lines of [`.env.example`](.env.example). For example, as the fleet admin:

   ```sh
   export FLEET=gf_test_DemoFleetAdm_RZvcR4VVSBKlp0YunydYCRYtALnJCvalVuSoIPbCUrw0SIg8D
   curl -s localhost:8080/api/v1/vessels -H "X-API-Key: $FLEET"
   curl -s localhost:8080/api/v1/facilities -H "X-API-Key: $FLEET"
   ```

   In Swagger UI, press **Authorize**, paste a key, then use **Try it out** on any route.
   [Using the API](#using-the-api) walks through a booking, a status change and the history.

   The demo data: three vessels, a private warehouse `DEMO-WH01` of the demo operator, and four cargoes
   of the demo operator, one per status, with their history and status events (the worker publishes the
   events to Kafka at start-up and the consumer audits them in `cargo_events`). Details:
   [`internal/infra/database/seed/README.md`](internal/infra/database/seed/README.md).

   | Demo key (role) | What to try |
   |---|---|
   | `DEMO_OPERATOR_API_KEY` (operator) | `GET /cargoes` lists 4 cargoes, one per status; `GET /cargoes/{id}/tracking` is the customer view: facilities only, departures and arrivals, no internal entry |
   | `DEMO_VIEWER_API_KEY` (viewer) | `GET /cargoes` is empty (a viewer cannot book, and sees only its own cargo); an operator cargo id answers `404` |
   | `DEMO_TRACKER_API_KEY` (tracker) | All 4 cargoes; the history in the internal view: coordinates, vessel positions, the internal entry and the correction marks |
   | `DEMO_FLEET_ADMIN_API_KEY` (fleet admin), `DEMO_ADMIN_API_KEY` (admin) | The same internal view; `GET /vessels` and `GET /facilities/DEMO-WH01` with coordinates |

   ```sh
   export OPERATOR=gf_test_DemoOperator_HZ7Xj9jrE3OYjaQ9l7WZecYPtVnMj91cVoAyUzpkKnX0Im877
   export TRACKER=gf_test_DemoTracker1_WRay9aAShhxNQxIcMk8vUrVkXgBmEBmVB6itQIq5XW20gEjex
   curl -s localhost:8080/api/v1/cargoes -H "X-API-Key: $OPERATOR"
   # the in-transit cargo's history: the customer view, then the internal view
   curl -s localhost:8080/api/v1/cargoes/019af0d0-0000-7000-8000-000000000302/tracking -H "X-API-Key: $OPERATOR"
   curl -s localhost:8080/api/v1/cargoes/019af0d0-0000-7000-8000-000000000302/tracking -H "X-API-Key: $TRACKER"
   ```

6. Open the demo web UI at <http://localhost:8080/demo/> (<http://localhost:8080/> leads there too).
   Pick a role in the header: the page calls the API as that role, through nginx, with the role's demo key;
   the key stays on the demo server and never reaches the browser. Open a cargo to see its history as a
   timeline and its route on the map (an in-transit or delivered cargo replays its voyage once). Then report
   a new location for `Demo Cygnus` (in the page, or `PUT /api/v1/vessels/{id}/location` in Swagger UI with
   the tracker key) and watch the ship glide there on the next 5 s refresh, leaving a wake. Opening a vessel
   also shows the sea conditions at its position, from the free Open-Meteo Marine API.

   ![The demo UI as the tracker: the in-transit cargo's track, its history and the vessels at their coordinates](docs/assets/demo-internal-view.jpeg)

   The same cargo as the operator (a customer system, Q34): `Demo Cygnus` is at sea, so it is not on the
   map, and the history lists milestones instead of positions.

   ![The demo UI as the operator: no vessel at sea on the map and a history of milestones](docs/assets/demo-customer-view.jpeg)

   | Role | What it can do in the demo UI |
   |---|---|
   | Viewer | Read: vessels without coordinates, public ports; no cargo (it cannot book). Any action it sends gets the API's `403`, shown in the page |
   | Operator | Book a cargo (with an `Idempotency-Key`), edit and cancel its own cargo, move it `pending` → `in_transit` → `delivered`, add tracking entries and correct its own manual ones; sees vessels only at facilities it may see |
   | Tracker | Every cargo and every coordinate; report vessel locations (pick a facility or click the map), move cargo status, add internal or customer tracking entries and correct manual ones |
   | Fleet admin | Every cargo and coordinate; register, rename, re-size, move and soft-delete vessels; add facilities (click the map for coordinates), deactivate and reactivate them |
   | Admin | All of the above |

   Every write sends the version the page last read as `If-Match`, so a form left open while another client
   changed the resource shows the API's `412` next to it; a closed cargo shows `409`, a bad field `422` with
   its field errors. The demo checks nothing itself: what you see is the API's answer.

7. Optional: traces, metrics and dashboards. `make docker-run-obs` starts the same stack plus Grafana
   (<http://localhost:3000>, dashboards "API overview" and "Events"), Prometheus (<http://localhost:9090>)
   and Jaeger (<http://localhost:16686>).

8. Stop it:

   ```sh
   make docker-down               # stops everything, keeps the data
   docker compose down -v         # also deletes the data: the next start is a fresh, seeded database
   ```

**If a port is taken** (another Postgres on 5432, say), start with other host ports:
`POSTGRES_PORT=5452 KAFKA_PORT=9093 make docker-run`. Port `8080` is fixed.
**If `make` is missing:** `docker compose up -d --build --wait` does the same as `make docker-run`.

## Run it with Docker

Needs Docker with Compose v2.

```sh
make docker-run          # builds the image, starts everything, waits until it is healthy
curl localhost:8080/readyz
make docker-down         # http://localhost:8080/docs while it runs
```

`make docker-run` starts Postgres, runs the migrations and the demo seed (automatically, every time;
the seed is safe to run again), then Kafka, two API replicas, the worker and nginx on port `8080`.
The demo API keys are the `DEMO_*_API_KEY` lines of [`.env.example`](.env.example), one per role.

| Need | Command |
|---|---|
| Another program holds port 5432 or 9092 | `POSTGRES_PORT=5452 KAFKA_PORT=9093 make docker-run` |
| Traces, metrics and dashboards | `make docker-run-obs`: Jaeger `localhost:16686`, Prometheus `localhost:9090`, Grafana `localhost:3000` |
| The end-to-end stack (fresh in-memory database, port 18080) | `make docker-down && make docker-test-up && make test-e2e && make docker-test-down` |

## Run it locally

Needs Go 1.27 and Docker (for Postgres and Kafka).

```sh
cp .env.example .env     # plain NAME=value lines; a variable already set in your shell wins
make deps-up             # Postgres (migrated and seeded) and Kafka in containers
make run                 # the API on :8080, metrics on :9464
make run-worker          # in a second terminal: relay, audit consumer, cleanup; metrics on :9465
make run-demo            # optional, a third terminal: the demo web UI on http://localhost:8081/demo/
```

The binaries read only process environment variables; `make run` and `make run-worker` load `.env` for you.
`make migrate-up`, `make seed`, `make sqlc` and `make mocks` are there when you change the schema or queries.

## Configuration

Every variable is validated at start-up; an invalid value stops the process with a message that lists the
allowed values (never the rejected value). Empty or unset means the default. Full notes are in
[`.env.example`](.env.example).

| Variable | Default | Allowed |
|---|---|---|
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `HTTP_PORT` | `8080` | 1–65535 |
| `HTTP_REQUEST_TIMEOUT` | `10s` | a duration above zero |
| `HTTP_MAX_BODY_BYTES` | `1048576` | at least 1 |
| `HTTP_MAX_IN_FLIGHT` | `20` | at least 1, at most `DB_MAX_CONNS` |
| `SHUTDOWN_DRAIN_DELAY` | `0s` (`3s` in compose) | a duration, zero or more |
| `DATABASE_URL` | required | a `postgres://` URL |
| `DB_MAX_CONNS` | `20` | at least `HTTP_MAX_IN_FLIGHT`; at least 2 for the worker (Q44) |
| `DB_CONNECT_TIMEOUT`, `DB_MAX_CONN_LIFETIME`, `DB_MAX_CONN_IDLE_TIME` | `5s`, `1h`, `30m` | durations above zero |
| `METRICS_PORT` | `9464` | 1–65535 |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty (no traces sent) | an `http(s)://` URL |
| `AUTH_REFRESH_INTERVAL` | `10s` | a duration above zero |
| `AUTH_MAX_SNAPSHOT_AGE` | `5m` | at least 3 × `AUTH_REFRESH_INTERVAL` |
| `KAFKA_BROKERS` | `127.0.0.1:9092` | comma-separated `host:port` |
| `KAFKA_TOPIC_PARTITIONS` | `6` | 1–10000 |
| `OUTBOX_RETENTION` | `168h` | a positive duration |
| `DEMO_HTTP_PORT` | `8081` (`8080` in compose) | 1–65535; the demo web UI only |
| `DEMO_API_URL` | `http://127.0.0.1:8080` | an `http(s)://` URL; the demo web UI only |
| `DEMO_VIEWER_API_KEY`, `DEMO_TRACKER_API_KEY`, `DEMO_OPERATOR_API_KEY`, `DEMO_FLEET_ADMIN_API_KEY`, `DEMO_ADMIN_API_KEY` | required by the demo web UI (compose passes the seeded keys) | well-formed API keys |
| `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB`, `POSTGRES_PORT` | `gofloat`, `gofloat`, `gofloat`, `5432` | compose only |

## Using the API

Every route under `/api/v1` needs an `X-API-Key` header and the route's permission; `/livez`, `/readyz`
and `/docs` need none. A missing or bad key is one generic `401`; a known key without the permission is `403`.

| Method and path | What it does | Permission |
|---|---|---|
| `GET /facilities`, `GET /facilities/{code}` | List or read facilities the caller may see | `facilities:read` |
| `POST /facilities`, `PATCH /facilities/{code}`, `POST /facilities/{code}/deactivate`, `…/reactivate` | Manage facilities | `facilities:write` |
| `GET /vessels`, `GET /vessels/{id}` | List or read vessels | `vessels:read` |
| `POST /vessels`, `PATCH /vessels/{id}` | Register a vessel, change name or capacity | `vessels:write` |
| `PUT /vessels/{id}/location`, `POST /vessels/{id}/positions/{position_id}/correction` | Report or correct a position | `vessels:location` |
| `DELETE /vessels/{id}` | Soft-delete a vessel | `vessels:delete` |
| `GET /cargoes`, `GET /cargoes/{id}` | List or read cargo bookings | `cargoes:read` |
| `POST /cargoes`, `PATCH /cargoes/{id}`, `POST /cargoes/{id}/cancel` | Book, edit, cancel | `cargoes:write` |
| `PATCH /cargoes/{id}/status` | `pending` → `in_transit` → `delivered` | `cargoes:status` |
| `GET /cargoes/{id}/tracking` | Movement history, oldest first | `tracking:read` |
| `POST /cargoes/{id}/tracking` | Add or correct a tracking entry | `tracking:write` |

Roles bundle these permissions: `viewer` and `operator` are customer systems that see only their own
cargo; `tracker`, `fleet_admin` and `admin` are internal ([`docs/roles.md`](docs/roles.md)).

The examples below use the demo keys: `export OPERATOR=<DEMO_OPERATOR_API_KEY>` and
`export FLEET=<DEMO_FLEET_ADMIN_API_KEY>` from `.env.example`.

### Register a vessel

```sh
curl -i -X POST localhost:8080/api/v1/vessels -H "X-API-Key: $FLEET" -H 'Content-Type: application/json' \
  -d '{"name":"Atlantic Star","capacity_tonnes":5000,"location":{"facility_code":"NLRTM"}}'
```

```http
HTTP/1.1 201 Created
ETag: "1"
Location: /api/v1/vessels/01a25d43-b3d6-7df4-ba74-4269d5d84a3c

{
  "id": "01a25d43-b3d6-7df4-ba74-4269d5d84a3c",
  "name": "Atlantic Star",
  "capacity_tonnes": 5000,
  "location": {"latitude": 51.948, "longitude": 4.142, "facility_code": "NLRTM"},
  "version": 1,
  "created_at": "2026-12-10T00:04:07.766914Z",
  "created_by": "019af0d0-0000-7000-8000-000000000004",
  "updated_at": "2026-12-10T00:04:07.766914Z",
  "updated_by": "019af0d0-0000-7000-8000-000000000004",
  "deleted_at": null,
  "deleted_by": null
}
```

### Book cargo, safe to retry

`POST /cargoes` takes an optional `Idempotency-Key`. The booking is committed before the `201` goes out;
if the answer is lost, the client sends the same request with the same key and gets the stored answer
back for 24 hours instead of a second booking (Q16).

```sh
curl -i -X POST localhost:8080/api/v1/cargoes -H "X-API-Key: $OPERATOR" -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: 7f3c9b2e-booking-1' \
  -d '{"description":"Coffee beans","weight_tonnes":12.5,"vessel_id":"01a25d43-b3d6-7df4-ba74-4269d5d84a3c",
       "origin":{"facility_code":"NLRTM"},"destination":{"facility_code":"SGSIN"}}'
```

```http
HTTP/1.1 201 Created
ETag: "1"
Location: /api/v1/cargoes/01a25d43-b409-798b-b78c-ff5df5fd8452

{
  "id": "01a25d43-b409-798b-b78c-ff5df5fd8452",
  "description": "Coffee beans",
  "weight_tonnes": 12.5,
  "vessel_id": "01a25d43-b3d6-7df4-ba74-4269d5d84a3c",
  "status": "pending",
  "origin": {"latitude": 51.948, "longitude": 4.142, "facility_code": "NLRTM"},
  "destination": {"latitude": 1.264, "longitude": 103.84, "facility_code": "SGSIN"},
  "owner_client_id": "019af0d0-0000-7000-8000-000000000003",
  "version": 1,
  "created_at": "2026-12-10T00:04:07.817632Z",
  "created_by": "019af0d0-0000-7000-8000-000000000003",
  "updated_at": "2026-12-10T00:04:07.817632Z",
  "updated_by": "019af0d0-0000-7000-8000-000000000003"
}
```

Sending it again with the same key answers `201` with the same cargo. The same key with a different body
is `422 idempotency.key_reused`; a retry while the first is still running waits up to 2 s, then gets
`409 idempotency.in_progress` with `Retry-After: 1`. `POST /cargoes/{id}/tracking` works the same way.

Cancelling (`POST /cargoes/{id}/cancel` with `If-Match`) is also committed before its `200`: it frees the
vessel's capacity, writes a tracking entry and queues a status event in the same transaction.

### Move it forward

Every write to an existing record sends the version it read in `If-Match`. A missing one is `428`, a stale one `412`.

```sh
curl -i -X PATCH localhost:8080/api/v1/cargoes/01a25d43-b409-798b-b78c-ff5df5fd8452/status \
  -H "X-API-Key: $OPERATOR" -H 'Content-Type: application/json' -H 'If-Match: "1"' -d '{"status":"in_transit"}'
```

```http
HTTP/1.1 200 OK
ETag: "2"

{"id": "01a25d43-b409-798b-b78c-ff5df5fd8452", "status": "in_transit", "version": 2, "…": "…"}
```

The `200` means the change is committed in Postgres. The `cargo.status_changed` event reaches Kafka and
the audit table a moment later, asynchronously ([sequence below](#a-status-change-end-to-end)).

### Read the history

```sh
curl "localhost:8080/api/v1/cargoes/01a25d43-b409-798b-b78c-ff5df5fd8452/tracking?limit=10" -H "X-API-Key: $OPERATOR"
```

```json
{
  "data": [
    {"id": "01a25d43-b413-74c1-b10f-6645ba8a9a19", "source": "created", "location": {"facility_code": "NLRTM"},
     "status_at_time": "pending", "visibility": "customer", "note": null,
     "recorded_at": "2026-12-10T00:04:07.827312Z", "vessel_id": "01a25d43-b3d6-7df4-ba74-4269d5d84a3c"},
    {"id": "01a25d43-b440-777c-8308-2bf7a80b7d52", "source": "status_change", "location": {"facility_code": "NLRTM"},
     "status_at_time": "in_transit", "visibility": "customer", "note": null,
     "recorded_at": "2026-12-10T00:04:07.87249Z", "vessel_id": "01a25d43-b3d6-7df4-ba74-4269d5d84a3c"}
  ],
  "next_cursor": null
}
```

A customer key sees the facility only and the customer-facing entries; a key with `internal:read` also
sees exact coordinates and the vessel's raw positions merged in (Q34). Lists are cursor-paginated: pass
`next_cursor` back as `cursor`.

### When something is wrong

```sh
curl -i -X POST localhost:8080/api/v1/cargoes -H "X-API-Key: $OPERATOR" -H 'Content-Type: application/json' \
  -d '{"description":"","weight_tonnes":-1,"vessel_id":"x"}'
```

```http
HTTP/1.1 422 Unprocessable Entity
Content-Type: application/problem+json

{
  "type": "about:blank",
  "title": "Unprocessable Entity",
  "status": 422,
  "detail": "The request has invalid fields.",
  "code": "validation.failed",
  "request_id": "f3a624eafbf3a24d895af399b10b11a7",
  "errors": [
    {"field": "description", "message": "is required"},
    {"field": "destination", "message": "is required"},
    {"field": "origin", "message": "is required"},
    {"field": "vessel_id", "message": "must be a UUID"},
    {"field": "weight_tonnes", "message": "must be positive, at most 999999999.999, with at most 3 decimals"}
  ]
}
```

A viewer key on `POST /vessels` gets `403` with `"code": "auth.forbidden"` in the same shape.

## Architecture

```text
client ──> nginx :8080 ──┬──> api-1 ─┐                 ┌──> worker: outbox relay ──> Kafka ──> audit consumer
   rate limits, body     └──> api-2 ─┴──> PostgreSQL <─┤
   size, request id                                    └──> worker: cleanup (idempotency keys, audited outbox)
```

- **nginx** enforces per-key (20 r/s) and per-IP (100 r/s) rate limits, a 1 MB body limit, sanitizes
  `X-Request-ID`, hides `/metrics`, and fails over between the replicas on connection errors and timeouts.
- **API replicas** keep no state between requests. A request goes through
  `Recover → RequestID → Tracing → AccessLog → Timeout → BodyLimit → LoadShed → Authenticate → Require(permission) → handler`.
  `/livez`, `/readyz` and `/docs` stop before the timeout, load shedding and authentication.
- **Authentication** checks keys against an in-memory snapshot of the key table, reloaded every 10 s, so a
  request costs no database query for its key (Q15).
- **The worker** runs the outbox relay (one active replica through a Postgres advisory lock), the audit
  consumer and the cleanup job, and serves `/livez`, `/readyz` (Postgres and Kafka) and `/metrics`.
- **Shutdown** drains in-flight requests for 15 s, then 2 s of grace, then closes resources in reverse
  order: 19 s in all, under Compose's 20 s stop period.

Inside a replica, a request flows down through one file per layer:

```text
routes.Mount           internal/infra/webserver/routes       path + method -> Require(permission) -> handler
handler                internal/infra/webserver/handlers     in.Parse(r) -> service -> out.Send(w)
request/response       internal/dto                          Zog validation, JSON shapes
service                internal/service                      business rules, visibility, transactions
store interface        internal/infra/database               interfaces.go, errors, transactions
repository             internal/infra/database/repository    sqlc rows <-> internal/entity
```

HTTP status codes exist only in the web layer, generated sqlc types never leave the repository, and only
services open transactions. [`AGENTS.md`](AGENTS.md) lists the rules the code follows.

## Data model

Weights and capacities are in **tonnes** (`numeric(12,3)`); coordinates are WGS 84 degrees (`numeric(9,6)`);
timestamps are UTC `timestamptz`, returned as RFC 3339; ids are UUIDv7 generated by the application.

```mermaid
erDiagram
    api_clients ||--o{ api_keys : holds
    api_clients ||--o{ facilities : "owns (private)"
    api_clients ||--o{ cargoes : owns
    facilities ||--o{ vessels : "located at"
    facilities ||--o{ cargoes : "origin / destination"
    vessels ||--o{ vessel_positions : "position log"
    vessels ||--o{ cargoes : carries
    cargoes ||--o{ tracking_entries : history
    cargoes ||--o{ outbox : "status events"
    outbox ||--o| cargo_events : "audited as"
    api_clients ||--o{ idempotency_keys : sends

    facilities {
        text code PK
        text name
        facility_kind kind
        numeric latitude
        numeric longitude
        uuid owner_client_id FK
        bigint version
    }
    vessels {
        uuid id PK
        text name
        numeric capacity_tonnes
        text facility_code FK
        bigint version
        timestamptz deleted_at
    }
    vessel_positions {
        uuid id PK
        uuid vessel_id FK
        numeric latitude
        numeric longitude
        text facility_code FK
        uuid corrects_id FK
    }
    cargoes {
        uuid id PK
        uuid vessel_id FK
        text origin_facility_code FK
        text destination_facility_code FK
        numeric weight_tonnes
        cargo_status status
        uuid owner_client_id FK
        bigint version
    }
    tracking_entries {
        uuid id PK
        uuid cargo_id FK
        tracking_source source
        cargo_status status_at_time
        tracking_visibility visibility
        uuid corrects_id FK
    }
    outbox {
        bigint id PK
        uuid event_id
        uuid aggregate_id
        jsonb payload
        jsonb trace_context
        timestamptz published_at
    }
    cargo_events {
        uuid event_id UK
        uuid cargo_id
        cargo_status old_status
        cargo_status new_status
        timestamptz occurred_at
        timestamptz received_at
    }
    idempotency_keys {
        uuid client_id PK
        text method PK
        text path PK
        text key PK
        bytea request_hash
        timestamptz expires_at
    }
```

`tracking_entries`, `vessel_positions` and `cargo_events` are append-only: database triggers reject
`UPDATE`, `DELETE` and `TRUNCATE`, even from direct SQL. A wrong entry is corrected by a new entry that
points at it. [`docs/entities.md`](docs/entities.md) has every column and constraint.

## A status change, end to end

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant N as nginx
    participant A as API replica
    participant P as PostgreSQL
    participant R as Worker: relay
    participant K as Kafka
    participant U as Worker: audit consumer

    C->>N: PATCH /cargoes/{id}/status, If-Match "1"
    N->>A: proxied to either replica
    A->>P: BEGIN, lock cargo row, check version and transition
    A->>P: UPDATE cargoes, INSERT tracking_entries, INSERT outbox (with trace context)
    A->>P: COMMIT
    A-->>C: 200, ETag "2" (the change is durable)
    loop every 500 ms, only the replica holding the advisory lock
        R->>P: SELECT unpublished outbox rows in id order
        R->>K: produce to cargo.status_changed, key = cargo id
        K-->>R: acknowledged
        R->>P: UPDATE outbox SET published_at
    end
    K->>U: record (one partition per cargo keeps its order)
    U->>P: INSERT cargo_events ON CONFLICT (event_id) DO NOTHING
    U->>K: commit offset after the database commit
```

Delivery is at least once and storage exactly once: a relay crash after Kafka's acknowledgement publishes
the event again, and the unique `event_id` keeps one audit row. A message that can never be stored goes to
`cargo.status_changed.dlq` unchanged; a database error is retried with backoff. The trace that starts at the
request continues through the publish and the consume spans. Bookings work the same way in step 6: the
`201` follows the commit.

## Design decisions

The full reasoning, with the alternatives that were rejected, is in [`docs/decisions.md`](docs/decisions.md).

| Decision | Choice | Why |
|---|---|---|
| Writes and Kafka (Q7, Q8) | Commit to Postgres, publish later from a transactional outbox | A `200` never depends on Kafka being up; no event is lost or published for a rolled-back change |
| Concurrent updates (Q13) | Versions with `If-Match` (`412`/`428`), row locks inside the transaction | Two clients editing the same record never overwrite each other silently |
| Retries (Q16, Q36) | `Idempotency-Key` on the two POSTs that could duplicate; `PUT`/`DELETE` recognise their own repeat | nginx and clients retry; a booking must never be made twice |
| History (Q2, Q19) | Append-only tables guarded by triggers; corrections are new rows | "Cargo movements must be fully logged" holds even against direct SQL |
| Deleting (Q26) | Vessels are soft-deleted; cargo is never deleted | See below |
| Authentication (Q15, Q23, Q25) | Hashed API keys per client system, checked from an in-memory snapshot | No per-request query; keys identify systems; a JWT login can be added behind the same seam |
| Visibility (Q28, Q34) | Customers see only their own cargo and facilities; `internal:read` sees exact coordinates | Another client's cargo is `404`, as if it did not exist |
| Data access (Q6) | `pgx` + `sqlc`, migrations with `golang-migrate`, every one with a `down` | Typed SQL, no ORM, integrity in the database |
| Scale (Q14) | Two stateless replicas behind nginx, one worker | Shows failover, shared rate limits and per-cargo event order |

**Why cargo has no `DELETE`.** A booking is a commercial record: once made, its history, its tracking
entries and its status events must stay. A booking that falls through is **cancelled**
(`POST /cargoes/{id}/cancel`), which keeps the record, frees the vessel's capacity, writes a tracking entry
and emits a status event. Delivered and cancelled are final states.

## Errors

Every error is an RFC 9457 `application/problem+json` body with a stable `code` and the `request_id`, built
in three layers:

1. **Repositories** turn `pgx` errors into database sentinels: not found, unique violation (with its
   constraint name), foreign key, check violation.
2. **Services** turn those into `*apperr.Error` values with a kind and a code, for example
   `facility.code_taken` (conflict) or `vessel.deleted` (conflict). Services know no HTTP status.
3. **`httpx.Handle`** maps the kind to a status (`404`, `409`, `412`, `422`, `503`…), adds
   `WWW-Authenticate` to a `401` and `Retry-After` to a `503` or `409 …in_progress`, and answers anything
   unknown as a generic `500` whose cause is logged, never sent.

Validation errors (`422`) list every field in `errors`, sorted, and never echo the rejected value. A request
that runs past its time limit is `503 request.timeout`; a replica shutting down answers `503 server.shutting_down`.

## Tests

| Command | What runs |
|---|---|
| `make test-unit` | Unit tests (`go test -short ./...`) |
| `make test-integration` | Unit + integration tests against real Postgres and Kafka in containers (testcontainers) |
| `make cover` | The same with coverage of `internal/`, `pkg/`, `configs/`; fails below 80% |
| `make test-e2e` | Through nginx on the e2e stack; every response is checked against `api/openapi.yaml` |
| `make docker-run && bash test/e2e/smoke.sh` | Failover, rate limits, shutdown, health and telemetry on the full stack |
| `make lint` | `golangci-lint` with the integration and e2e tags |
| `make bench-up && make bench-seed BENCH_SCALE=0.1 && make load SCENARIO=reads` | k6 scenarios and query plans on a seeded stack ([`docs/benchmarks.md`](docs/benchmarks.md)) |

The integration tests include a Kafka outage, a relay crash after the broker's acknowledgement, two
consumers keeping each cargo's order, the dead-letter topic, the outbox cleanup and the audit backfill. One
more explains every paged query and fails when it is not served by its index without a sort (NFR-13).

## Where each challenge criterion is covered

| Criterion | Where |
|---|---|
| Vessel and cargo CRUD, cargo status, tracking history | [Using the API](#using-the-api), [Data model](#data-model) |
| Cargo movements fully logged | Append-only tables in [Data model](#data-model); [A status change](#a-status-change-end-to-end) |
| Event-driven status updates with Kafka (bonus) | [A status change, end to end](#a-status-change-end-to-end) |
| Layered, idiomatic Go; error handling | [Architecture](#architecture), [Errors](#errors) |
| Concurrency and data integrity | [Design decisions](#design-decisions) (versions, locks, idempotency, constraints) |
| Scalability | [Architecture](#architecture): stateless replicas, nginx, worker |
| API documentation | Swagger UI at `/docs`, [`api/openapi.yaml`](api/openapi.yaml) |
| Docker setup | [Run it with Docker](#run-it-with-docker), [Run it locally](#run-it-locally) |
| Tests and coverage | [Tests](#tests) |
| Observability | `make docker-run-obs`; structured logs, traces from request to consumer, lag metrics and alerts |
