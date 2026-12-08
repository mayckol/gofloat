# gofloat: Requirements

Functional (FR) and non-functional (NFR) requirements of the logistics API. Each requirement has an ID that use cases ([`use-cases.md`](use-cases.md)), test cases and the roadmap refer to.

- **Source** says where a requirement comes from: `Challenge` (the original brief) or a decision/assumption ID from [`decisions.md`](decisions.md).
- **Worst case** says what goes wrong for the business if the requirement breaks; it ranks what to test hardest.
- Actors are defined in [`roles.md`](roles.md); entities and their fields in [`entities.md`](entities.md).

---

## Functional requirements

### Vessels

| ID | Requirement | Source | Worst case if it breaks |
|---|---|---|---|
| FR-01 | An API client can register a vessel with name, capacity in tonnes and an optional location (coordinates, a logistics site code, or both). The response is `201` with `Location` and `ETag`. | Q1 | Vessels can't be added, so no cargo can be created |
| FR-02 | An API client can list vessels, paginated by cursor. Deleted vessels are hidden unless `?include_deleted=true`. | Q1, Q11 | Clients can't find a vessel to assign cargo to |
| FR-03 | An API client can get one vessel's details: name, capacity, current location. Without `internal:read` the location shows only the logistics site, or at sea, never coordinates (Q34). | Challenge | The core "vessel details" requirement fails |
| FR-04 | An API client can update a vessel's name and capacity (`PATCH /vessels/{id}`) and, separately, its location (`PUT /vessels/{id}/location`, Q24). `If-Match` is required on the `PATCH` and optional on the location `PUT`. A capacity below the weight the vessel currently carries is rejected. | Q1, Q13, A5 | A vessel ends up carrying more than its capacity, or two editors overwrite each other |
| FR-05 | Every vessel location change appends a position to the vessel's position log, in the same transaction. A change is any difference in latitude, longitude or logistics site code. Past positions are never changed. | Q19 | Where a ship was is lost, and cargo history has gaps |
| FR-06 | An API client can delete a vessel, sending `If-Match`. The delete is soft: the vessel is marked with `deleted_at` and `deleted_by`, stays readable by id, and its history is untouched. It is refused with `409 vessel.has_active_cargo` while cargo on board is `pending` or `in_transit`. A deleted vessel can't receive cargo, reassignments or positions (`vessel.deleted`); its name can be reused. | A3, Q26 | A retired ship keeps getting cargo, or its history points at nothing |

### Logistics sites

| ID | Requirement | Source | Worst case if it breaks |
|---|---|---|---|
| FR-31 | API clients with `logistics-sites:read` can list logistics sites in ascending code order with an opaque cursor, a limit from 1 to 100 (default 20), and an optional `kind` filter. Clients see public logistics sites and their own private logistics sites. Clients with `internal:read` see logistics sites across owners. Both reads default to active logistics sites and accept `include_inactive=true` to include visible inactive logistics sites. Detail returns the site's catalog coordinates and a quoted version ETag. Hidden, excluded inactive and unknown logistics sites return `404 logistics_site.not_found`. | Q21, Q34 | Clients can't find a valid logistics site code or can read another client's private logistics site |
| FR-39 | A `fleet_admin` or `admin` with `logistics-sites:write` can create a public logistics site or assign it to an existing owner. Create returns `201`, `Location` and `ETag: "1"`. PATCH edits name, kind and coordinates. PATCH, deactivate and reactivate require a current quoted `If-Match` and return the stored logistics site and ETag. A current-version repeat of a lifecycle transition preserves the row and ETag. Each change records the acting client. A used code returns `409 logistics_site.code_taken`. A case-insensitive active-name conflict returns `409 logistics_site.name_taken`. Inactive logistics sites remain in history and are rejected in new locations with `422 location.logistics_site_inactive`. | Q21, Q27 | A logistics site is assigned to the wrong client, or an edit overwrites a concurrent change |

Creating or patching a logistics site requires a single JSON object. Empty, malformed, non-object (including literal `null`), trailing-value and unknown-field bodies return `400 request.malformed`. Invalid fields return `422 validation.failed` with field names and messages. An unknown owner returns `422 logistics_site.owner_not_found`. Public codes use UN/LOCODE and any supplied UN/LOCODE matches the code. Private codes use 3–16 uppercase letters, digits or hyphens and start with a letter or digit. Catalog latitude is within −90 to 90 and longitude within −180 to 180, inclusive, with up to six decimal places.

### Cargoes

| ID | Requirement | Source | Worst case if it breaks |
|---|---|---|---|
| FR-07 | An API client can create a cargo with description, weight in tonnes, an existing vessel, an origin and a destination (each a logistics site, coordinates, or both; Q35). It starts as `pending`. Once the booking and capacity reservation commit, the API returns `201` with `Location` and `ETag`. | Challenge, Q4 | Cargo can't be registered |
| FR-08 | Creating a cargo writes a `created` tracking entry at the cargo's origin, in the same transaction. | Q2 | History has no starting point |
| FR-09 | An API client can list cargoes, filtered by status and/or vessel, paginated by cursor. | Challenge, Q11 | Clients can't see what is pending or on a ship |
| FR-10 | An API client can get one cargo, including its status and vessel. | Challenge | The core "retrieve cargo" requirement fails |
| FR-11 | An API client can update a cargo's description (until delivered) and its weight, vessel, origin and destination (only while `pending`), sending `If-Match`. | Q4, A10 | Delivered records change after the fact |
| FR-12 | An API client can change a cargo's status, forward only: `pending → in_transit → delivered`, sending `If-Match`. Any other transition, including any change from `delivered` or `cancelled`, is `409`. Cancelling goes through FR-34. | Challenge, Q3 | A delivered cargo goes back to pending; the audit trail lies |
| FR-13 | A status change writes, in one transaction: the new status, a `status_change` tracking entry and an outbox event. Either all three are saved or none. | Q2, Q8 | Status and history disagree, or an event is lost |
| FR-14 | The total weight of `pending` and `in_transit` cargo on a vessel never exceeds its capacity. Checked on cargo create, reassignment, weight change and vessel capacity decrease, safely under concurrent requests. | A5 | A ship is overloaded on paper |
| FR-40 | Marking a cargo `delivered` writes its `status_change` tracking entry at the cargo's destination, not at the vessel's location; `in_transit` uses the vessel's location (Q35). | Q35 | A door delivery shows up in the history as the ship's position at sea |
| FR-15 | Cargo cannot be deleted; it is closed as `delivered` or `cancelled`. | A3, Q26 | Audit history disappears |
| FR-34 | An API client can cancel a `pending` cargo (`POST /cargoes/{id}/cancel`, `If-Match`, optional `note`). In one transaction: status `cancelled`, a `status_change` tracking entry, an outbox event; the vessel's capacity is freed. From any other status: `409 cargo.invalid_transition`. | Q3, Q26 | A dropped booking keeps blocking a ship's capacity forever |

### Tracking

| ID | Requirement | Source | Worst case if it breaks |
|---|---|---|---|
| FR-16 | An API client can add a manual tracking entry (location required: coordinates, a logistics site code or both, where a location with only a site code uses the site's coordinates; optional note) to a cargo that is not `delivered` or `cancelled`. The vessel and status at that moment are recorded automatically; `recorded_at` is set by the server. | Q2, A7, A9 | Movements can't be reported |
| FR-17 | An API client can read a cargo's complete movement history: its tracking entries plus its vessel's positions while the cargo was `in_transit`, oldest first, paginated. Every item carries the same `location` object; a corrected item carries `corrected_by` and stays in the list. Without `internal:read` the client gets the customer view (Q34): no coordinates, arrivals at and departures from logistics sites instead of raw vessel positions, only the entries meant for the customer, and only the latest version of a corrected entry. | Challenge, Q19 | The core "tracking history" requirement fails |
| FR-18 | Tracking entries can never be changed or deleted, not even with direct SQL. | Challenge, A4 | History can be rewritten; the audit requirement fails |
| FR-35 | An API client can correct a wrong `manual` tracking entry (`POST /cargoes/{id}/tracking` with `corrects_id` and a required `note`) or a wrong vessel position (`POST /vessels/{id}/positions/{position_id}/correction`). The original stays; history marks it `corrected_by`. Each row can be corrected once. Correcting the vessel's latest position also updates its current location. | A4, Q26 | A wrong report stays in the history as truth forever |

### Events (bonus)

| ID | Requirement | Source | Worst case if it breaks |
|---|---|---|---|
| FR-19 | Every cargo status change produces one event `{event_id, cargo_id, old_status, new_status, occurred_at}` published to Kafka topic `cargo.status_changed`, keyed by cargo. | Challenge, Q7 | Downstream systems never learn about changes |
| FR-20 | Cargo writes can commit while Kafka is down. The relay publishes their pending status events after recovery. Events of one cargo are published in the order they happened. | Q8 | Missing or out-of-order events |
| FR-21 | A background consumer logs each event and stores it in `cargo_events` exactly once, even if Kafka delivers it twice. | Challenge | Duplicate or missing audit rows |
| FR-22 | A message the consumer can never process goes to a dead-letter topic; a database error is retried without losing the message. | Q8 | One bad message blocks all events, or a DB outage loses events |
| FR-37 | The worker deletes outbox rows in small batches only when `published_at` is older than `OUTBOX_RETENTION` (default 7 days) and `cargo_events` contains the same `event_id`. A published event missing from the audit survives Kafka expiry and can be recovered exactly once into the audit table. | Q26 | Premature cleanup loses the recovery copy, or completed events accumulate |

### Cross-cutting API behaviour

| ID | Requirement | Source | Worst case if it breaks |
|---|---|---|---|
| FR-23 | Every endpoint except `/livez`, `/readyz` and `/docs` requires a valid key (`X-API-Key: gf_<env>_<key_id>_<secret><checksum>`): well-formed with a valid checksum, known, not revoked, not expired, its client not disabled. Otherwise one generic `401` with `WWW-Authenticate: ApiKey realm="gofloat"`; the specific reason is only logged. Unknown paths under `/api/v1` also return `401` to unauthenticated callers, not `404`. | Q15, A8 | Anyone can change data |
| FR-32 | Every route requires a permission (reads included); a key whose role lacks it gets `403 auth.forbidden`, checked before the body, `If-Match` or idempotency key is looked at. Roles and permissions as in [`roles.md`](roles.md). | Q22 | A read-only client changes data, or a port system deletes ships |
| FR-33 | Keys expire (at most 90 days), can be rotated with overlap and revoked, without restarting the API. A new or revoked key takes effect on every replica within `AUTH_REFRESH_INTERVAL` (10 s); expiry is exact. A replica whose key snapshot is older than `AUTH_MAX_SNAPSHOT_AGE` (5 min) reports not ready. Within 14 days of expiry, responses carry `X-API-Key-Expires-At`. | Q15, Q23 | A leaked key works forever, or a partner is cut off without warning |
| FR-36 | Every business change records who made it: `created_by` / `updated_by` on vessels and cargoes, `deleted_by` on vessels, `created_by` on tracking entries and vessel positions, each the client of the API key used. Disabling a client or revoking a key records the person (`--by`). | Q27 | Nobody can tell which system changed or deleted a record |
| FR-38 | Each cargo belongs to the client that created it (`owner_client_id`). A client without `cargoes:all` (`viewer`, `operator`) lists, reads, edits, cancels, changes status of and reads or writes tracking for only its own cargo; any other cargo id returns `404`. Clients with `cargoes:all` (`tracker`, `fleet_admin`, `admin`) see all. Vessels and public logistics sites are visible to every client. | Q28 | One customer reads another customer's cargo, contents and route |
| FR-24 | Input is validated against the rules below; malformed JSON or unknown fields → `400`, rule violations or a value of the wrong JSON type → `422` with a per-field error list. | Challenge | Bad data reaches the database |
| FR-25 | Every response is JSON: resources as objects, lists as `{data, next_cursor}`, errors as `application/problem+json` with a stable `code`. Errors from nginx use the same format. | Challenge, A2 | Clients can't parse errors reliably |
| FR-26 | Versioned resources (vessel, cargo, logistics site) return a quoted version as an `ETag`; writes require `If-Match` (`428` if missing, `412` if stale), except `PUT /vessels/{id}/location`, where it is optional and checked only when sent (Q24). | Q13 | Lost updates between concurrent clients |
| FR-27 | `POST /cargoes` and `POST /cargoes/{id}/tracking` with an `Idempotency-Key` run at most once per client, path and key for 24 h; a matching retry replays the original successful status, headers and body. A different body returns `422`. A duplicate waiting more than 2 s for the same key claim gets `409 idempotency.in_progress` with `Retry-After`. The client generates one key per intended operation and reuses it, with the same body, on every retry. Other routes ignore the header: vessel and logistics site creation rely on their unique fields (`409`), status changes and cancellation on `If-Match` and the transition checks (Q16). | Q16 | A retry after a lost response books a second cargo or adds a permanent duplicate tracking entry |
| FR-28 | Lists use cursor pagination: `limit` 1–100 (default 20) and an opaque `cursor`. | Q11 | Unbounded responses; slow pages |
| FR-29 | The API is documented in OpenAPI 3.1 and served with Swagger UI at `/docs`. | Q11, Challenge | Evaluators and clients can't discover the API |
| FR-30 | `/livez` reports the process is up; `/readyz` reports whether its dependencies are reachable and turns `503` during shutdown. | Q14 | Traffic goes to an instance that can't serve it |

### Validation rules

| Field | Rule |
|---|---|
| `vessel.name` | Required, 1–100 characters after trimming, unique ignoring case (A11) |
| `vessel.capacity_tonnes` | Required, number > 0 and ≤ 1,000,000, up to 3 decimals |
| `location` | Object; must contain coordinates, a `logistics_site_code`, or both; `null` is rejected (`422`); sent to `PUT /vessels/{id}/location`, it replaces the whole location |
| `location.latitude` / `location.longitude` | −90..90 / −180..180, both present or both absent, up to 6 decimals (A6) |
| `location.logistics_site_code` | Code of an active logistics site the client may see (`422 location.logistics_site_not_found` if unknown or another client's private logistics site; `422 location.logistics_site_inactive` if deactivated) |
| `logistics_site.code` | Required on create, never changed: UN/LOCODE for a public logistics site, or `^[A-Z0-9][A-Z0-9-]{2,15}$`; unique (`409 logistics_site.code_taken`) |
| `logistics_site.kind` | `seaport`, `airport`, `terminal`, `warehouse` or `depot` |
| `logistics_site.owner_client_id` | Optional UUID of an existing client; `null` makes the logistics site public |
| `tracking.location` | Required on manual tracking entries |
| `cargo.description` | Required, 1–500 characters after trimming |
| `cargo.weight_tonnes` | Required, number > 0, up to 3 decimals |
| `cargo.origin` / `cargo.destination` | Required on create; each a `location` object as above (a logistics site, coordinates, or both); may be equal (Q35) |
| `cargo.vessel_id` | Required, UUID of an existing vessel (`422` if it doesn't exist) |
| `status` (on `PATCH /cargoes/{id}/status`) | `in_transit` or `delivered`; `cancelled` is only reachable through the cancel endpoint (`422` here) |
| `tracking.visibility` | Optional, `internal` or `customer`. An entry written by the cargo's owner is always `customer`; one written by a platform system defaults to `internal` (Q34) |
| `tracking.note` | Optional, ≤ 500 characters; required (1–500) on a correction |
| `corrects_id` | UUID of a `manual` tracking entry of the same cargo (or a position of the same vessel) not already corrected; else `422` / `409` |
| `Idempotency-Key` | Optional, 1–255 printable ASCII characters; read only on `POST /cargoes` and `POST /cargoes/{id}/tracking`, ignored elsewhere |
| `If-Match` | A quoted version, e.g. `"3"` |
| `X-API-Key` | `gf_` + `live` or `test` + `_` + 12 base62 `key_id` + `_` + 43 base62 secret + 6 base62 CRC32 checksum; anything else, or a wrong checksum, is `401` without any lookup |
| `limit` | Integer 1–100 |
| Request body | ≤ 1 MiB (`413`) |

---

## Non-functional requirements

Each NFR names how it is checked; the wave that delivers it is in [`roadmap.md`](roadmap.md).

### Architecture and code

| ID | Requirement | Checked by |
|---|---|---|
| NFR-01 | Layered, modular code: handlers, services, repositories, models per domain package; layers depend only downward through interfaces. | Review; packages import no layer above them |
| NFR-02 | Idiomatic Go on the latest release; errors wrapped with `%w` and sentinel errors per layer (Q20); `gofmt`, `go vet` and `golangci-lint` clean. | `make lint` in every wave |
| NFR-03 | Dependencies managed with Go modules; SQL access generated by sqlc. | `go mod verify`, `make sqlc` leaves no diff |

### Data integrity

| ID | Requirement | Checked by |
|---|---|---|
| NFR-04 | Integrity is enforced by the database, not only by code: foreign keys, CHECK constraints, enum types, unique indexes, add-only triggers. | Integration tests that bypass the service and hit the constraint |
| NFR-05 | Every schema change is a versioned migration with a working `down`. | Migration up/down/up test |
| NFR-06 | Timestamps are stored and returned in UTC (RFC 3339); IDs are UUIDv7. | Unit + e2e tests |

### Reliability and scale

| ID | Requirement | Checked by |
|---|---|---|
| NFR-07 | API instances keep no state between requests; any request can go to any replica. | e2e through nginx with 2 replicas |
| NFR-08 | Graceful shutdown: on SIGTERM an instance stops taking new requests and finishes in-flight ones within 15 s. | Shutdown test; stopping a replica under load (Wave 1.3, 3.2) |
| NFR-09 | One API replica going down causes no client errors beyond the requests it was serving. | Wave 1.3 and 3.2 checks |
| NFR-10 | Overload protection: per-key and per-IP rate limits (`429`) and a per-instance in-flight limit (`503` + `Retry-After`). | k6 scenarios (Wave 3.2) |
| NFR-11 | Events are delivered at least once to Kafka and stored exactly once in `cargo_events`, in order per cargo. | Kafka outage and relay restart after broker acknowledgement (Wave 2.5) |

### Performance (sized on the assumptions in `decisions.md`)

| ID | Requirement | Checked by |
|---|---|---|
| NFR-12 | Reads: p95 under 100 ms at about 200 requests/s across the stack on a developer machine. Informational, not a gate. | k6 report (Wave 3.2) |
| NFR-13 | Every list and history query uses an index and is bounded by pagination (no unbounded scans). | `EXPLAIN` checks in integration tests for the list queries |

### Security

| ID | Requirement | Checked by |
|---|---|---|
| NFR-14 | Key secrets are random (32 bytes from a CSPRNG), stored only as SHA-256 hashes, shown once at issue, compared in constant time and never logged; logs show the client name, role and `key_id`. | Unit test; log review |
| NFR-25 | Authentication adds no database query per request, for valid and unknown keys alike (in-memory snapshot, Q15). | Unit test counting store calls; integration: 1,000 requests with random key ids cause no queries |
| NFR-26 | Authentication is behind an `Authenticator` / `KeyStore` seam, so a per-key cache or a JWT login for people can be added without touching handlers or authorization (Q25). | Review; a unit test runs authorization with a fake `Authenticator` |
| NFR-15 | Containers run as non-root; the project's own image is distroless; third-party containers (nginx, Postgres) run pinned official images as a non-root user; secrets come only from env. | Dockerfile review; smoke TC-2 (project image and nginx) and TC-24 (Postgres and seed) |
| NFR-16 | `/metrics` and internal services are not reachable from other machines; Postgres listens on the host loopback only, for host tools. | e2e: `GET /metrics` through nginx is refused; smoke TC-21 (`docker compose port postgres 5432` is `127.0.0.1:<port>`) |
| NFR-17 | Internal error details never reach the client; a `500` has a generic message and the request ID. | Unit test on the error writer |

### Observability

| ID | Requirement | Checked by |
|---|---|---|
| NFR-18 | Structured JSON logs (zap) with `request_id`, client name, `trace_id`, `span_id` on every line written while serving a request. | Unit test on the logging middleware |
| NFR-19 | Traces cover HTTP → database → Kafka → consumer in one trace. | Jaeger check (Wave 2.5) |
| NFR-20 | Metrics: request rate, errors and latency per route; rejections by reason; outbox lag; consumer lag; age of the oldest published event missing from the audit. Show these on Grafana and alert before Kafka retention expires (Q26). | Grafana check (Waves 1.5, 3.2) |

### Delivery and testing

| ID | Requirement | Checked by |
|---|---|---|
| NFR-21 | `make docker-run` starts the full stack from a clean machine with one command; the API answers at `http://localhost:8080`. | Clean-machine run (Wave 3.1) |
| NFR-22 | Unit tests (services, handlers with mocks), integration tests (repositories against a real Postgres) and e2e tests (against `docker-compose.test.yml`). | `make test` |
| NFR-23 | At least 80% coverage of `internal/`, `pkg/` and `configs/` (generated sqlc code, mocks and test helpers excluded), from unit + integration tests. | `make cover` |
| NFR-24 | README with local and Docker setup, API examples (request and response) and design decisions. | Wave 3.1 review |
