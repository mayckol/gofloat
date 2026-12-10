# gofloat: Decisions

Every decision, convention and assumption behind [`roadmap.md`](roadmap.md). Waves refer to them by ID: `Q` for decisions taken with the owner, `A` for assumptions still open to change at a review gate.

---

## Read this first: what we did not know

The challenge describes **what** the system must do, but gives no numbers for **how much**. Several choices below (replicas, rate limits, pool sizes, indexes, Kafka over RabbitMQ, no cache, no partitioning) depend on those numbers. To choose more precisely we would need the information below. Until we have it, each choice is sized for the default in the "Assumed" column, and the last column says which decision to revisit when the real number arrives.

### Load and traffic

| Unknown | Why it matters | Assumed | Revisit |
|---|---|---|---|
| Throughput: average and peak requests per second | Number of replicas, nginx rate limits, DB pool size, load-shedding limit | ~200 req/s peak, one region | Q12, Q14, load-shedding N |
| Read/write ratio | Whether a cache or a read replica is worth it; index strategy | Read-heavy, about 80% reads (cargo and tracking lookups) | No cache today; add a read replica or cache if reads dominate further |
| Writes per cargo: status changes and tracking entries per day | Growth of `tracking_entries`, cost of the history query | A few status changes and up to tens of manual entries per cargo | A4, Wave 2.3 indexes |
| Vessel position frequency (how often a ship reports its location) | Growth of `vessel_positions`, cost of the history `UNION ALL` | At most every few minutes per vessel | Q19, A7; partition by time if it is every few seconds |
| Traffic shape: steady, daily peaks, or bursts (for example a port's batch upload) | Burst size of the rate limiter, need for a bulk endpoint | Steady with short bursts | Q12 burst settings |

### Data

| Unknown | Why it matters | Assumed | Revisit |
|---|---|---|---|
| Number of vessels, cargoes per vessel, cargoes per year | Indexes, list pagination, capacity-check cost | Thousands of vessels; up to ~5,000 active cargoes per vessel | A5, Wave 2.2 indexes |
| How long history must be kept (legal or business retention) | Archiving, partitioning, Kafka retention | Postgres keeps business history and the event audit permanently. Kafka retains status events for 7 days. Q26 governs technical rows. | Q7, A4 |
| Size of a cargo record (descriptions, documents, attachments) | Body size limit, storage | Small JSON, no files | Q12 body limit |

### Clients and operations

| Unknown | Why it matters | Assumed | Revisit |
|---|---|---|---|
| Who the clients are (internal systems, partners, a web or mobile app) and how many | Auth model, rate limit per client, CORS | A handful of trusted systems, hundreds of keys at most | Q11, Q15 |
| Whether clients need different permissions (read-only, vessel admin) | Roles instead of one actor | Five roles (Q22) | Q22 |
| Number of clients and keys | Memory and reload cost of the key snapshot | Unknown; the design must not depend on it. Estimated: thousands at most (keys belong to systems, not people) | Q25 growth path: about 50–100k keys → reload only changed keys; about 1M keys or many replicas → per-key cache |
| Whether people (not systems) will log in, and how many | A second authentication path (login through an identity provider) | None today | Q25: add a JWT authenticator; people never become API keys |
| Who else reads cargo events (audit only, or also notifications and analytics) | Justification for Kafka, topic design | Audit now, more consumers later | Q7, Q8 |
| Latency targets (SLO) | Index and query work, timeouts | p95 under 100 ms for reads | NFRs in Wave 0.1 |
| Availability target and where it runs (Kubernetes, a cloud load balancer, one or several regions) | nginx vs a managed load balancer, a single nginx as a limit | Docker Compose, one nginx | Q12, Q14 |

---

## Gaps in the requirements

Points the challenge leaves open, and where each one is answered. Every answer is either a decision taken with the owner (`Q`) or an assumption (`A`).

### Domain rules

| Gap | Answer |
|---|---|
| Can clients create or change vessels, or only read them? (the challenge only says "retrieve vessel details") | Q1: full CRUD |
| Which status transitions are allowed? Can a delivered cargo go back? | Q3: forward only, `409` otherwise |
| When is a cargo assigned to a vessel, and can it move to another one? | Q4: required at creation; reassignment only while `pending` |
| Is vessel capacity enforced, and in which unit? | A5: tonnes, enforced on every path that changes the load |
| What is a "location", and is a vessel's past location kept? | A6 (coordinates + facility code), Q21 (`facilities`), Q19 (`vessel_positions`) |

### History and audit

| Gap | Answer |
|---|---|
| Who creates tracking entries: clients, the system, or both? | Q2: both |
| Does a vessel move appear in its cargo's history? | Q19, A7: yes, through `vessel_positions`, without copying rows |
| Can cargo, vessels or tracking entries be deleted? | Q26, A3, A4: business data is never erased. Vessels are soft-deleted (who + when); cargo is closed as `delivered` or `cancelled`; wrong tracking entries and positions are corrected by a new entry |
| Can one client see another client's cargo? | Q28: no. Cargo belongs to the client that created it; `viewer` and `operator` see only their own, internal roles see all |
| Who created or changed a record? | Q27: `created_by` / `updated_by` / `deleted_by` hold the client that made the change |
| What exactly is in an event, and what if the queue is down? | Q8: outbox; nothing is lost while Kafka is down |

### API behaviour

| Gap | Answer |
|---|---|
| Authentication and authorization (the challenge mentions none) | Q15, Q22, Q23, A8: database-backed API keys with roles |
| Two clients changing the same cargo at the same time | Q13: optimistic locking with `ETag` / `If-Match` |
| A client retrying a request after a timeout | Q16: `Idempotency-Key` stored in Postgres |
| Large lists | "API conventions": cursor pagination, max 100 per page |
| Shape of errors and of "consistent JSON responses" | A2, "API conventions", Q20 |

### Running in production

| Gap | Answer |
|---|---|
| More than one instance of the API | "Running several instances", Q14 |
| Too many requests | Q12: nginx rate limits + load shedding in Go |
| Deploys and restarts without dropping requests | "Running several instances": graceful shutdown + nginx failover |
| Observability beyond logs | Q9, Q17 |

---

## Decisions

Taken with the owner in the grill session on 2026-12-03 and after two independent reviews of the roadmap.

| ID | Topic | Decision |
|---|---|---|
| Q1 | Vessels | Full CRUD (create, list, get, update, delete), plus demo seed data |
| Q2 | Tracking | Explicit (`POST /cargoes/{id}/tracking`) **and** automatic (one entry when a cargo is created and one on every status change) |
| Q3 | Cargo status | Enum `pending`, `in_transit`, `delivered`, `cancelled`. Moves forward only: `pending → in_transit → delivered`, or `pending → cancelled` (a booking dropped before departure, through `POST /cargoes/{id}/cancel`). `delivered` and `cancelled` are final. Any other transition returns `409`. Postgres `ENUM` type plus a Go typed constant |
| Q4 | Cargo and vessel | `vessel_id` is required when the cargo is created. It can be reassigned only while the cargo is `pending` |
| Q5 | Router | `chi` |
| Q6 | Data access | `pgx/v5` + **sqlc** (queries generated from SQL) + `golang-migrate` |
| Q7 | Queue | **Kafka** (single node, KRaft mode). Messages keyed by `cargo_id`, so each cargo's events stay in order and can be replayed |
| Q8 | Event delivery | Transactional outbox: the status change and its outbox row are written in one transaction, and a relay publishes to Kafka |
| Q9 | Telemetry | OpenTelemetry traces + metrics; Jaeger, Prometheus and Grafana (with a provisioned dashboard) |
| Q10 | Tests | `testcontainers-go` for repository/integration tests; e2e runs against `docker-compose.test.yml` |
| Q11 | API extras | Cursor pagination, OpenAPI 3.1 + Swagger UI, `Idempotency-Key` on the two POSTs that can duplicate (Q16), API key auth |
| Q12 | Request protection | **nginx**: rate limits, body size limit, timeouts. **Go**: in-process load shedding |
| Q13 | Concurrent updates | Optimistic locking: a `version` column returned as `ETag`; clients send `If-Match`; a mismatch returns `412`, a missing header returns `428` |
| Q14 | Scale demo | 2 API replicas (`api-1`, `api-2`) behind nginx on `:8080` |
| Q15 | API keys | Keys live in Postgres (`api_clients`, `api_keys`): only a SHA-256 hash of the secret is stored; every key expires (90 days maximum) and can be revoked; a client can hold several live keys so rotation overlaps. Sent as `X-API-Key: gf_<env>_<key_id>_<secret><checksum>`: `env` is `live` or `test`; `key_id` is 12 base62 characters (public); `secret` is 43 base62 characters (32 random bytes from a CSPRNG); `checksum` is 6 base62 characters of CRC32 over the rest, so secret scanners and the API can reject a mistyped or fake key offline. Base62 has no `_`, so splitting the header is unambiguous. The hash is computed and compared (constant time) even when the `key_id` is unknown, so response timing doesn't reveal which ids exist. Keys go only in the header, never in a URL. All live keys are held in memory in an immutable map swapped through `atomic.Pointer`, reloaded every `AUTH_REFRESH_INTERVAL` (10 s; 200 ms in tests): **authenticating a request never queries the database**, for valid and unknown keys alike. A revoked key or a new key takes effect within one interval; expiry is exact. If a reload fails, the last snapshot stays, the error is logged and `auth_key_refresh_errors_total` / `auth_key_snapshot_age_seconds` expose it. The API is not ready until the first load succeeds, and turns not ready again when the snapshot is older than `AUTH_MAX_SNAPSHOT_AGE` (5 min), so a long database outage can't keep a revoked key working forever. Each key row has `updated_at` (for the later "reload only changes" step) and `last_used_at` (written in background batches, so the platform team can see whether an old key is still in use before revoking it). Within 14 days of expiry, responses carry `X-API-Key-Expires-At` and `auth_keys_expiring` counts them, so a partner isn't cut off without warning |
| Q16 | Idempotency scope and store | Only `POST /cargoes` and `POST /cargoes/{id}/tracking` take an `Idempotency-Key`: there a lost response followed by a retry books a second cargo (capacity counted twice) or adds a tracking entry that can never be deleted. The other writes are already safe to retry: vessel and facility creation hit their unique name or code (`409`), and status changes and cancellation hit `If-Match` or the transition check (`412` / `409`). The client generates one key per intended operation and reuses it with the same body on every retry; a successful response is replayed for 24 h. The key identifies the operation, never the content: two identical cargoes are two operations with two keys and both are created. A random UUID per operation, or an id taken from the client's own record (`order-8812-line-2`), both work; a hash of the body does not, because it would merge identical cargoes into one. The client stores the key with its pending record before sending, so a retry after its own restart reuses it. Keys are scoped to client, method and path, so two clients, or two cargoes' tracking paths, never clash. Stored in **Postgres**, in the same transaction as the resource. No Redis in the stack. Business references (a booking number on cargo, a report id on tracking entries) were considered instead and left for later: revisit once we know what the integrations can supply consistently |
| Q17 | Observability containers | Behind a compose profile: `make docker-run` starts the core stack; `make docker-run-obs` adds Jaeger, Prometheus and Grafana |
| Q18 | Phase 0 | All six archify diagrams and the use-case document stay in scope. *Superseded in part by Q39: the six diagrams, `docs/test-cases.md`, `docs/api.md` and `docs/index.md` were dropped; the use-case document stays* |
| Q19 | Vessel movement history | A vessel location change appends one row to an add-only `vessel_positions` table. A cargo's history combines its own tracking entries with its vessel's positions while it was `in_transit` (see A7) |
| Q20 | Errors across layers | Sentinel errors per layer, wrapped upward, mapped to HTTP in one place (see "Error handling across layers") |
| Q21 | Facilities | Every named location is a **facility** in table `facilities` (it replaces the earlier fixed `ports` list). `code` is the primary key and never changes: a public facility uses its UN/LOCODE (which already covers seaports, airports, rail and road terminals and inland depots); a private site uses a code of its own such as `ACME-WH01` (CHECK `^[A-Z0-9][A-Z0-9-]{2,15}$`). Fields: `unlocode` (optional), `name`, `kind` (`seaport`, `airport`, `terminal`, `warehouse`, `depot`), latitude, longitude, `owner_client_id` (`null` = public; set = that client's private site, visible only to that client and to `internal:read`), `version`, `deactivated_at` / `deactivated_by`, `created_by` / `updated_by`. About 20 real seaports are seeded by migration (foreign keys and tests depend on them). Facilities are managed through the API with `facilities:write` (`fleet_admin`, `admin`): create, edit name, kind and coordinates (`If-Match`), deactivate, reactivate. Never deleted, because history points to them; a deactivated facility is refused in a new location (`422 location.facility_inactive`) and stays in history. Editing a facility's coordinates does not change history: each location row stores its own coordinates. An unknown code, or another client's private facility, returns `422 location.facility_not_found`. `airport` is only a facility kind: air cargo is out of scope. Renamed from *place* to *facility* in Wave 2.0 (table, routes, permissions `facilities:read` / `facilities:write`, codes `facility.*` and `location.facility_*`), because the word names what it is: where cargo is received and handed over. Two active facilities can't share a name ignoring case (`409 facility.name_taken`, also on reactivation). Deactivating an inactive facility, or reactivating an active one, returns `200` with the facility unchanged whatever the `If-Match` version, so a retry after a lost answer is safe; `If-Match` is still required (`428`) |
| Q22 | Roles and permissions | Every route requires a permission (reads included), default deny. Five roles map to permissions in one lookup map (see "Roles and permissions" below and [`roles.md`](roles.md)). A missing permission returns `403 auth.forbidden`. A test walks the chi routes (`chi.Walk`) and fails if any non-exempt route has no `Require(...)` |
| Q23 | Key management; no JWT | Keys are managed by CLI subcommands of the same binary (`api client create`, `api client disable`, `api key create`, `api key revoke`), not by HTTP endpoints. JWT and an external identity provider were rejected: a client secret would still be long-lived and need the same table; tokens can't be revoked before they expire on stateless replicas without a denylist (the same snapshot again); one service gets nothing from offline verification. Full reasoning in "Why API keys and not JWT" below; when to add JWT is in Q25 |
| Q24 | Vessel location route | A vessel's location changes only through `PUT /vessels/{id}/location` (permission `vessels:location`), so port and AIS systems can report moves without the right to edit or delete ships. `PATCH /vessels/{id}` changes name and capacity only. `If-Match` is optional on the location route: a position report is a new fact, so a feed doesn't have to read the vessel first; when sent, it is checked |
| Q25 | Auth growth path | The number of keys and users is unknown, so the code depends on two seams, not on today's mechanism: `Authenticator.Authenticate(r) → Principal{Kind: client or user, ID, Name, Role, CredentialID}` (authorization reads only the `Principal`) and `KeyStore.Lookup(keyID)`. Measured estimates (one local run, order of magnitude): ~160 bytes per key in memory; a full reload of 100k keys ≈ 0.26 s, of 1M keys ≈ 1.2 s and 106 MB per replica every interval; checking a key ≈ 90 ns. Steps, each triggered by a real number, not built ahead: **(1)** about 50–100k keys → reload only rows with `updated_at` after the last reload, plus an occasional full reload; **(2)** about 1M keys or many replicas → per-key cache with TTL, negative cache and request coalescing behind the same `KeyStore`; **(3)** people log in → a second `Authenticator` for `Authorization: Bearer` JWTs from an identity provider (algorithm pinned; `iss`, `aud`, `exp`, `typ` checked), mapped onto the same five roles, while API keys stay for systems; **(4)** a partner requires OAuth → a client-credentials endpoint issuing 5–15 minute JWTs. Industry reference: Kong and Envoy keep credentials in memory; AWS authorizer results are cached 5 min by default; Auth0 tokens live 24 h, so 10 s revocation is strict |
| Q26 | Deleting things | Business data is never erased; it is closed with a status or a timestamp plus who did it. Technical data is removed when its job is done. **Vessel**: soft delete (A3). **Cargo**: `cancelled` status from `pending` (Q3), freeing capacity. Wave 2.3 adds the cancellation tracking entry and outbox row (D-0016). **Tracking entry, vessel position**: correction rows (A4). **API client / key**: disabled or revoked, with `disabled_by` / `revoked_by` (the person's name from the CLI `--by` flag). **Idempotency keys**: deleted after 24 h. **Outbox**: the worker deletes a published row only after `OUTBOX_RETENTION` (default 7 days from broker acknowledgement) has elapsed and a committed `cargo_events` row has the same `event_id`. **Cargo events**: never deleted. **Facilities**: deactivated, never deleted (Q21) |
| Q27 | Who changed what | Vessels, cargoes and facilities have `created_by` and `updated_by`; vessels also `deleted_by`, facilities `deactivated_by`; tracking entries and vessel positions have `created_by`. Each holds the `client_id` of the API key that made the change (from the `Principal`), so every business change can be traced to a client system. A full change-history table (old and new values) was not chosen: the add-only history tables already record movements and status changes |
| Q28 | Who sees which cargo | Each cargo has an owner: `owner_client_id`, the client whose key created it, never changed. Clients with `cargoes:all` (`tracker`, `fleet_admin`, `admin`: the platform's own systems) see and act on every cargo. Everyone else (`viewer`, `operator`: customer systems) sees and acts only on cargo it owns. The filter covers every cargo route: list, get, edit, cancel, status, tracking read and write. Someone else's cargo answers `404`, never `403`, so a client can't even learn that an id exists. Vessels and public facilities stay shared: every client needs them to book cargo; a private facility is seen only by its owner (Q21). Events keep `owner_client_id` in the payload. Full multi-tenancy (organisations owning clients, cargo and vessels) was not chosen: it touches every table, and nothing asks for isolated fleets |
| Q29 | Makefile targets before their files exist | Targets that need later-wave files (Docker, migrate, sqlc, seed) are written in their final form in Wave 1.1 and fail with the tool's own error until their wave adds the files. No placeholders, so later waves don't rewrite the Makefile. Wave 1.4 rewrote the database targets anyway, with the owner's approval: migrate, psql and sqlc were missing on the host, so the migrate and sqlc targets run pinned versions through `go run` and `seed` runs the compose `seed` service; `deps-up` dropped `kafka` until Wave 2.5; `deps-up` and `seed` build the image first, so they never run a stale or missing `gofloat:dev` |
| Q30 | When testcontainers-go arrives | In Wave 1.4, with the first database test, not in Wave 1.1: no unused dependency lands early. Wave 1.1 only sets up the `integration` and `e2e` build tags and make targets |
| Q31 | Folder layout | Layered, as the challenge asks (handlers/controllers, services, repositories, models), in the common Go API layout: `cmd/`, `configs/`, `internal/entity` (models), `internal/dto`, `internal/service` (services), `internal/infra/database` (repositories: `interfaces.go` + Postgres implementations, with migrations, queries, seed and sqlc output beside them), `internal/infra/webserver/{handlers,middleware}` (handlers), `internal/infra/{messaging,logger,telemetry,lifecycle}`, `pkg/{apperr,entity}`. Repository interfaces stay in `infra/database/interfaces.go` next to their implementations. Migrations live in the database package so they can be embedded in the binary. Replaces the first, feature-sliced layout (`internal/cargo`, `internal/vessel`, …) from Wave 1.1 |
| Q32 | Status when a request runs past its time limit | `503` with code `request.timeout` and `Retry-After`. It stays inside the documented status list and clients already retry `503`; the code tells it apart from overload. `504` is left to nginx, for an upstream that doesn't answer |
| Q33 | A key the replica can't check | Before the first key load succeeds, and while the snapshot is older than `AUTH_MAX_SNAPSHOT_AGE`, a key whose format and checksum pass gets `503 auth.unavailable` with `Retry-After: 1` and no `WWW-Authenticate`, whether its `key_id` is known or not. This departs from Q15's "keep using the last snapshot" past the max age: the replica fails closed, so a key revoked during a long database outage stops working, and it never answers `401` for a key it could not check, so a client retries instead of treating a good key as bad. A missing or malformed key, or a wrong checksum, still gets the generic `401`: that needs no key list. A snapshot younger than the max age keeps serving through failed reloads |
| Q34 | What a customer sees of locations and history | Two views of the same data, chosen by the permission `internal:read` (`tracker`, `fleet_admin`, `admin`: the platform's own systems). Customer systems (`viewer`, `operator`) get the **customer view**: (1) **No coordinates anywhere**, except on the cargo's own origin and destination, which the customer gave (Q35). A `location` carries only `facility_code`, or `facility_code: null` for "at sea" or for a facility the customer may not see (another client's private site); latitude and longitude are left out on vessels and on every history item. A ship carries many customers' cargo, so its exact track would expose other customers' logistics and is a security risk (theft, piracy, sensitive routes). Many ships broadcast AIS publicly, so this protects the link between a cargo and a ship more than the ship's position. (2) **Milestones, not raw positions, in a cargo's history.** Vessel positions are not listed; they become facility calls (`source = arrival` / `departure`, with `facility_code` and `recorded_at`), derived at read time from consecutive positions while the cargo is `in_transit` whose `facility_code` changes. Positions at sea are not shown. (3) **Only the entries meant for the customer.** `created` and `status_change` entries are shown. A `manual` entry is shown when the cargo's owner wrote it, or when a platform system wrote it with `visibility = customer`; a platform entry defaults to `internal`. A correction takes the visibility of the entry it corrects; the customer view shows only the latest version (a corrected entry is hidden, and `corrected_by` / `corrects_id` are left out). (4) **No internal fields:** `created_by` is left out. The **internal view** (`internal:read`) returns everything: exact coordinates, raw vessel positions, every entry with its corrections and notes. The rule lives in the service layer: the service returns the customer projection before any DTO is built, so a new route can't leak coordinates by mistake. `cargo_events` (the audit table fed from Kafka) has no API and stays internal |
| Q35 | Where a cargo starts and ends | A cargo has an **origin** (where it is collected) and a **destination** (where it is delivered), both required on create and editable only while `pending`. Each is the same `location` object as everywhere else: a facility (a hub, terminal or warehouse: `{"facility_code": "ACME-WH01"}`), raw coordinates (a customer's door: `{"latitude": …, "longitude": …}`), or both. Origin and destination may be the same facility (goods collected at a hub and brought back to it). The `created` tracking entry takes the origin as its location; the `delivered` status change takes the destination (the ship is not at the customer's door); `in_transit` still takes the vessel's location. The cargo's owner always sees its own origin and destination in full, coordinates included, because it gave them; other parts of the customer view stay as in Q34. Door coordinates can be a person's home, so they are personal data: logs never print them, and their retention is an open question (see "Further points"). Only the sea leg is modelled: collection and delivery legs by truck are recorded as tracking entries, not as their own legs |
| Q36 | Repeated vessel `PUT` and `DELETE` | nginx re-sends a `PUT` or `DELETE` once to the other replica after a send error or a read timeout, so the first copy may already have committed. Both are recognised from the stored row, with no request log: a `PUT /vessels/{id}/location` of the location the vessel already has changes nothing and answers `200`, whatever its `If-Match`, and logs no position; a `DELETE` of a vessel that the same client deleted at the version after its `If-Match` answers `204` again. Any other `DELETE` of a deleted vessel is `404`. Accepted trade-off: a feed that reports the same location twice on purpose logs it once, which is what FR-05 asks (a position is a change). |
| Q37 | Event pipeline details (Wave 2.5) | The outbox row also stores the W3C trace context of the request that changed the status (`trace_context`), so the relay's publish span and the consumer's span join that request's trace through the Kafka record headers. The broker never creates topics (`auto.create.topics.enable=false`): the worker creates `cargo.status_changed` with `KAFKA_TOPIC_PARTITIONS` partitions and the dead-letter topic `cargo.status_changed.dlq` with one partition, which keeps the bad message, key and headers unchanged. The audit consumer group is `cargo-audit`; the recovery procedure resets that group only. The worker has no HTTP API, but the shared config still requires `HTTP_MAX_IN_FLIGHT` ≤ `DB_MAX_CONNS`, so compose sets both to 5 for it. |
| Q38 | How often the worker checks the audit's oldest missing event | The worker computes `gofloat_audit_oldest_missing_age_seconds` at most once a minute; between checks the gauge reports the age of the event the last check found (0 when it found none), so it keeps growing while that event is missing. A failed check reports nothing and is tried again at the next scrape. The check anti-joins the whole outbox with the whole audit (`OldestUnauditedOutbox`): 35–58 ms and 5,295 buffers per call at 10% data, about 0.6 s at full scale, every 5 s scrape (`docs/benchmarks.md`, finding 1). Its only reader is the `AuditBehind` alert, which fires after 24 h, so minute resolution loses nothing. `gofloat_outbox_unpublished`, `gofloat_outbox_oldest_unpublished_age_seconds` (`OutboxLag`, on `outbox_unpublished_idx`) and `gofloat_kafka_consumer_lag` stay computed at every scrape |
| Q39 | Phase 0 deliverables (supersedes part of Q18) | The owner dropped the Phase 0 items that were never written: the six archify diagrams of Wave 0.2 (`context`, `erd`, `cargo-status`, `seq-status-change`, `seq-idempotent-post`, `deployment`), `docs/test-cases.md`, `docs/api.md` and `docs/index.md`. They are not needed. The use-case document stays. The roadmap marks them as dropped, not as done |
| Q40 | Relay round with a failed produce | Within one batch, after the first failed produce of a cargo, the relay marks none of that cargo's later events of the batch as published, even those Kafka acknowledged: the next round sends them again after the failed one, in outbox order, so the cargo's partition ends in order. Other cargoes' acknowledged events are marked as before. The extra copies on Kafka are accepted: the audit consumer keeps one row per `event_id`. Each produce result is matched to its event by record, since Kafka answers in its own order |
| Q41 | When a correction is recorded | A correction, of a tracking entry or of a vessel position, takes the `recorded_at` of the row it corrects: it describes the same moment, so the history lists it right after the wrong row (the `(recorded_at, id)` order puts the later id second) and `corrected_by` still marks the wrong row. A vessel position correction changes the vessel's current location only when the corrected position is the vessel's latest; the correction then is the latest position. Accepted side effect: a client that already paged past that moment sees the correction only when it reads the history again |
| Q42 | Facility of a tracking report | A tracking report resolves its facility inside the report's transaction with the lock bookings take (`LockForOwner`, `FOR SHARE`), so a facility deactivated at the same moment cannot end up in a new entry. The facility is locked before the cargo, as a booking locks it before the vessel. Errors stay `422 location.facility_not_found` and `422 location.facility_inactive` |
| Q43 | Items on a history page | A history page holds at most `limit` items, except that one vessel position can give both a departure and an arrival in the customer view: when that position comes first on the page, it is kept whole, so a page can hold `limit + 1` items and still always moves forward. A page can also hold fewer than `limit` items while `next_cursor` is set, because positions at sea give no item in the customer view; clients read until `next_cursor` is `null` |
| Q44 | Worker database connections | The active relay keeps one pooled connection for its advisory lock for as long as it holds it, so the worker needs a second connection for its other tasks. The worker refuses to start when `DB_MAX_CONNS` is below 2 (`invalid config`, one JSON line on stderr, exit 1). A standby relay borrows a connection only for each try of the lock and gives it back when the lock is refused |
| Q45 | Demo web UI | A separate binary, `cmd/demo`, renders one page and htmx fragments (Go `html/template`, templates and static files embedded, no build step). It holds no business rule and no database access: it calls `/api/v1` through nginx like any client, so every key check, permission, rate limit, view (Q34) and error is the API's own. nginx serves it under `/demo/` from a fixed address (`10.77.13.13`, static like the replicas) and redirects `/` there; it publishes no host port. **Keys stay server-side:** the page sends only a role name (a `SameSite=Strict`, `HttpOnly` cookie); the demo picks that role's seeded key from its own environment (`DEMO_*_API_KEY`, validated by `configs.LoadDemo`) and never writes a key into a page, a URL or a log; without a cookie it calls as `viewer`. **Not read-only:** each role sees the actions its permissions allow (from the `entity.Role` table): book, edit and cancel cargo, move its status, add and correct tracking entries, register, edit, move and delete vessels, add, deactivate and reactivate facilities. The demo validates nothing itself: form values go to the API as typed, and a `403`, `409`, `412`, `422` or `428` is shown next to the form with its status, title, code and field errors only. Writes send the version the page last read as `If-Match`, and the two POST routes that support it get one `Idempotency-Key` per rendered form (Q16). Actions must come from htmx (`HX-Request`), which a cross-site form cannot send without a CORS preflight the demo never allows. **External services, no key:** map tiles from OpenStreetMap (attribution shown), sea conditions from the Open-Meteo Marine API called by the demo server with a 3 s timeout and a 5-minute cache per spot (a failure shows "unavailable"), htmx 2.0.11 and Leaflet 1.9.4 from unpkg with pinned versions and SRI hashes. A customer role sees a vessel on the map only at a facility it may see (from `facility_code`), never at sea |

### D-0016 Defer cargo cancellation reasons

Wave 2.2 accepts no client-supplied cancellation reason on `POST /cargoes/{id}/cancel`. Sending `note` or `reason`, even as an empty string, returns `400 request.malformed`. Cancellation reasons have no scheduled delivery wave. Wave 2.3 adds the cancellation tracking entry and outbox row as described in UC-13.

### Cargo writes and Kafka ingestion (Q7, Q8, Q13, Q16)

Cargo creation, edits, status changes and cancellation return success after Postgres commits. A successful booking reserves capacity. A successful cancellation frees it, so a client can immediately submit a replacement booking. The vessel row lock (A5) serializes competing capacity claims across cargoes. Partitioning Kafka commands by cargo would still let two consumers compete for the last tonne on the same vessel.

We considered queueing all cargo commands, or queueing only updates. In the first design a broker acknowledgement can justify a `202 Accepted` receipt. Returning a confirmed `201` would also require waiting for the consumer's database commit. In the second design a client could receive `202` for cancellation and then have a synchronous replacement booking rejected because the original cargo still occupies capacity. Both designs require a way to look up pending, applied and rejected commands. Today the caller gets the outcome directly, including `412` for a stale version, `409` for an invalid transition and `422 vessel.over_capacity` for excess weight.

Starting in Wave 2.3, the transaction writes the cargo status, tracking entry and outbox row together. Kafka distributes committed status changes in Wave 2.5. Cargo writes can continue through a Kafka outage. The relay keys events by `cargo_id` to preserve each cargo's history across vessel reassignments. A relay crash after broker acknowledgement but before recording publication can cause redelivery. The consumer's unique `event_id` makes that redelivery produce one audit row.

An HTTP retry can reach another API replica and produce a second Kafka send. Kafka producer idempotence covers retries of the original send. Q16 covers the client's separate request and replays its original successful status, headers and body for 24 hours. A unique booking reference or report ID could prevent duplicate records even after that window. Returning the resource as it exists on retry can yield a different body and `ETag`, so the choice depends on what partners expect after losing a response. [Kafka delivery semantics](https://kafka.apache.org/design/#semantics)

### Event retention and recovery (Q7, Q8, Q26)

| Store | What it guarantees | Retention |
|---|---|---|
| Postgres outbox | A durable record of each committed status change for publication and audit recovery | Keep until publication, confirmation in the audit table, and expiry of the post-publication retention period |
| Kafka status topic | Ordered replay per cargo, with each consumer group tracking its own progress | 7 days |
| Postgres `cargo_events` | Permanent audit of status events, with one row per `event_id` | Permanent |

A broker acknowledgement confirms publication. Only the matching audit row confirms persistence in the audit table. If the consumer is offline beyond Kafka retention, its offset can fall behind the oldest available record. The retained outbox payload then supplies the missing event.

Monitor the age of the oldest published event without a matching audit row, measured from `published_at` (zero when caught up). Alert at 24 hours with the planned seven-day Kafka retention, and alert separately if monitoring loses the worker signal. A stalled consumer can leave the unpublished outbox count at zero even while audit falls behind. During recovery, keep enough Postgres disk space for the retained rows.

Resume from the audit group's offset while records remain in Kafka. If the offset has expired, pause the audit group, capture the earliest available offset for each partition, and backfill missing published events from the outbox in id order through a captured outbox id. Reuse the audit consumer's validation and insert, preserving the original `event_id` and `occurred_at`. Resume each affected partition at its captured earliest offset and check for remaining missing IDs. Repeat if Kafka retention advances during recovery. Overlap is safe because the audit insert ignores duplicate event IDs. This repair is scoped to the audit group.

The Compose deployment has one Kafka broker. Its six partitions allow parallel consumers but share that broker's failure domain. The outbox and audit tables also share one Postgres database. Broker replicas on separate nodes provide broker failover, Postgres replication can support database failover, and independently stored, restore-tested backups protect against database loss.

### Running several instances

| Concern | Decision |
|---|---|
| Idempotency shared across replicas | Claim the key for the client, method and path inside the business transaction. Retries survive key rotation and a crash before commit rolls back the claim. Apply the 2 s lock timeout only while claiming the key and restore the previous timeout before taking business locks. Return `409 idempotency.in_progress` when a competing claim times out. A fresh booking waiting for the vessel capacity lock must retain ordinary contention handling. See Wave 2.4. |
| Global rate limit | One nginx sees all traffic, so its counters cover both replicas. Two zones: per key, on the public `key_id` extracted from `X-API-Key` by an nginx `map` regex (the secret never reaches the zone or the logs; a malformed header maps to empty, which nginx doesn't count), at 20 r/s, burst 40; and per client IP (`$binary_remote_addr`), which catches random or malformed keys, at 100 r/s, burst 200. `/livez`, `/readyz` and `/docs` carry no key, so they use the per-IP limit only. Accepted trade-offs: during a rotation, a client with two live keys gets twice the per-key limit; and the per-key zone counts requests **before** the key is verified, so someone who knows a client's `key_id` could spend that client's quota with fake secrets. Accepted because the `key_id` is never returned by the API (only the client and the platform team's logs see it) and the attacker is still capped by the per-IP zone; the fix, if ever needed, is a per-key limit in Go after authentication, which needs a shared store. Limitation: more than one nginx node would need a shared store |
| Outbox relay order | Only one relay works at a time: it holds a session-level `pg_try_advisory_lock` on one pinned connection (taken again after a reconnect), and other worker replicas stand by, borrowing a connection only for each try (Q44). It reads unpublished rows in id order (partial index `WHERE published_at IS NULL`) and sets `published_at` only after Kafka acknowledges; after a cargo's failed produce, that cargo's later events of the batch wait for the next round (Q40) |
| Kafka delivers at least once | `cargo_events.event_id` is UNIQUE; the consumer inserts with `ON CONFLICT DO NOTHING` and commits the Kafka offset only after the DB commit |
| Migrations racing when replicas start | A separate one-shot `migrate` service, then a one-shot `seed` service; the API services start only after both complete successfully |
| Removing a replica from rotation | Open-source nginx has no active health checks. The upstream uses `max_fails=1 fail_timeout=5s`, and nginx retries a request on the other replica with `proxy_next_upstream error timeout`, `proxy_next_upstream_tries 2` and `proxy_connect_timeout 1s` (**not** on `503`: a load-shed `503` must reach the client with its `Retry-After`, and must not remove the replica). Why `timeout` too: a connect that timed out never sent the request, so retrying it is safe. After a request was sent, a send error or a read timeout makes nginx re-send `GET`, `HEAD`, `PUT` and `DELETE` once to the other replica; `POST`, `LOCK` and `PATCH` are never re-sent, because `non_idempotent` is not set. Accepted side effect: a `GET`, `HEAD`, `PUT` or `DELETE` whose replica hangs past the 20 s read timeout, or whose connection closes after the drain and grace, is re-sent once, so `PUT` and `DELETE` handlers must be safe to repeat. On SIGTERM the server stops accepting connections, nginx sends new requests to the other replica, and in-flight requests get up to 15 s to finish (compose `stop_grace_period: 20s`). Static upstream: compose gives the network a fixed subnet and pins `api-1` and `api-2` to fixed `ipv4_address` values, and the nginx upstream lists those two addresses directly (`server 10.77.13.11:8080`, `server 10.77.13.12:8080`), with no `resolve` and no `resolver`, so nginx needs no DNS and starts or restarts even while a replica is stopped (compose also sets `restart: unless-stopped` on nginx). Both replicas then always stay in the upstream: a connect to a stopped replica is refused or times out after 1 s and is retried on the other one, which then serves it, and a restarted replica comes back on the same address, so nginx sends it traffic again after its 5 s skip with no reload. Why `resolve` was dropped: with a re-resolving upstream (`server ... resolve` and a `resolver` with `valid=2s`), requests sent just after a replica exited got a `504` with one upstream address and no try on the other replica. Likely cause: the resolver removed the stopped replica's address while its connect was pending, nginx was left with one peer, and with one peer it does not retry the timed-out connect. A static upstream never shrinks, so the retry always has a second peer. Drain delay: after it stops accepting, the replica keeps running and refuses new connections for `SHUTDOWN_DRAIN_DELAY` before it exits; compose sets `SHUTDOWN_DRAIN_DELAY: 3s` on both replicas, and the delay overlaps the 15 s drain. Outside compose (`make run`) the default is `0s`: there is no proxy to fail over to, so Ctrl-C exits at once. It makes failover faster: during the delay nginx gets a refused connect (`error`) at once, retries on the other replica and skips the stopped one for 5 s, instead of waiting 1 s for a connect to a replica that is gone. Requests still running at 15 s are cancelled, their transaction rolls back, and the client gets a `503` problem response |
| Overload on one instance | A limit on requests in flight (a semaphore of size N, with N at most the DB pool size) that returns `503` + `Retry-After`. Sizing: 20 connections (`DB_MAX_CONNS`) and 20 requests in flight (`HTTP_MAX_IN_FLIGHT`) per replica; the api refuses to start when `HTTP_MAX_IN_FLIGHT` is above `DB_MAX_CONNS`. Two replicas use 40 connections, so with the worker and the tools the total stays under Postgres's default `max_connections` of 100, which is not changed. Accepted side effect: under full load, `/readyz` can wait for a free connection and answer `503`; nothing routes on `/readyz` (the compose healthcheck calls `/livez`, nginx uses passive health), so no replica leaves rotation because of it |

### API conventions

- **Actors:** five API roles (`viewer`, `tracker`, `operator`, `fleet_admin`, `admin`), see [`roles.md`](roles.md). Vessels and public facilities are shared; cargo is filtered by owner (Q28); customer systems see no coordinates and only the history meant for them (Q34).
- **Success shape:** a single resource is returned as a bare JSON object; a list is `{"data": [...], "next_cursor": "..." | null}`. A POST that creates something returns `201` with a `Location` header.
- **Errors:** RFC 9457 `application/problem+json` with a stable `code` (for example `cargo.invalid_transition`), a `request_id` and, for `422`, an `errors[]` list of `{field, message}`. nginx errors use the same format (see Wave 1.3).
- **Status codes:** `400` malformed JSON or unknown fields · `401` missing, malformed, unknown, revoked or expired key (one generic body with `WWW-Authenticate: ApiKey realm="gofloat"`; the real reason is only logged) · `403` the role lacks the permission · `404` not found · `405` method not allowed · `409` business-rule conflict or idempotency key in progress · `412` stale `If-Match` · `413` body too large · `422` validation failed (a field rule broken or a value of the wrong JSON type) or idempotency key reused with another body · `428` missing `If-Match` · `429` rate limited · `500` unexpected (details only in logs) · `503` overloaded, shutting down, or a well-formed key that can't be checked because the replica has no fresh key list (Q33).
- **Request pipeline and precedence:**
  ```
  nginx: rate limits (429), body size (413)
  → recover → request id → otel → access log → timeout → body limit → load shed (503)
  → Authenticate (401)      router-wide on /api/v1, unknown paths included
  → Require(permission) (403)   per route
  → decode + validate (400/422)
  → If-Match (428/412)
  → service: idempotency key + business rules (409/422)
  ```
  Load shedding and body limits run before authentication to protect the instance from unauthenticated floods. Authorization runs before decoding, `If-Match` and idempotency, so an unauthorised client can't probe whether a resource exists, read its version, or create idempotency records. An idempotent replay therefore always re-checks the caller.
- **Identity in logs:** the access log puts a small mutable carrier in the context before calling the next handler; `Authenticate` fills it with `client`, `role` and `key_id`, so the access line written on the way out shows who called. The carrier belongs to one request: `Authenticate` fills it from the request's own goroutine, and it is not safe for concurrent use.
- **ETag:** returned on every GET/POST/PATCH/PUT of a versioned resource as `ETag: "<version>"`. If a status PATCH fails with 412 after a lost response, the client does a GET and checks the state before retrying.
- **Pagination:** `?limit=` (default 20, max 100) and `?cursor=` (opaque base64 of the sort key). Lists are sorted by `(created_at DESC, id DESC)`; tracking history by `(recorded_at ASC, id ASC)`; facilities by `code`.
- **Versioning:** all routes are under `/api/v1`.

**Stable error codes.** These are the `code` values the HTTP layer writes, plus three that only nginx writes (marked in the table). Clients and the `http_rejected_total{reason}` metric of Wave 1.5 rely on them. Every `503` the app writes carries `Retry-After: 1`. A domain error may carry its own code (for example `cargo.invalid_transition`); the codes below are the defaults of each kind and the ones the HTTP layer owns.

| Code | Status | When |
|---|---|---|
| `internal` | 500 | An unexpected error or a panic; the cause is only logged |
| `request.timeout` | 503 | The request ran past `HTTP_REQUEST_TIMEOUT` (Q32) |
| `request.malformed` | 400 | Malformed JSON, an empty body, a second JSON value, an unknown field, or a body of the wrong top-level type |
| `request.too_large` | 413 | The body is larger than `HTTP_MAX_BODY_BYTES` |
| `validation.failed` | 422 | A field rule is broken or a value has the wrong JSON type; lists `errors[]` |
| `route.not_found` | 404 | No route matches the path |
| `route.method_not_allowed` | 405 | The path exists but not for this method |
| `resource.not_found` | 404 | Default code of `ErrNotFound` |
| `resource.conflict` | 409 | Default code of `ErrConflict` |
| `precondition.failed` | 412 | Default code of `ErrPreconditionFailed`: the `If-Match` version is stale, or is not one quoted version |
| `precondition.required` | 428 | A write that needs `If-Match` was sent without it |
| `request.in_progress` | 409 | Default code of `ErrInProgress`: the same request is still running; sent with `Retry-After: 1` |
| `server.unavailable` | 503 | Default code of `ErrUnavailable` |
| `server.shutting_down` | 503 | The server stopped waiting for requests, or `/readyz` after shutdown started |
| `server.overloaded` | 503 | `HTTP_MAX_IN_FLIGHT` requests are already running |
| `server.not_ready` | 503 | `/readyz` with a failing check |
| `auth.unauthenticated` | 401 | Default code of `ErrUnauthenticated`; sent with `WWW-Authenticate` |
| `auth.forbidden` | 403 | Default code of `ErrForbidden` |
| `auth.unavailable` | 503 | A well-formed key while the replica has no fresh key list: before the first load, or once the snapshot is older than `AUTH_MAX_SNAPSHOT_AGE` (Q33); no `WWW-Authenticate` |
| `request.rate_limited` | 429 | Written by nginx: a key or an IP went over its rate limit; sent with `Retry-After: 1` |
| `upstream.unavailable` | 502 | Written by nginx: no replica could be reached |
| `upstream.timeout` | 504 | Written by nginx: a replica did not answer in time (1 s to connect, 20 s to read) |

### Roles and permissions

| Permission | Routes |
|---|---|
| `vessels:read` | `GET /vessels`, `GET /vessels/{id}` |
| `vessels:write` | `POST /vessels`, `PATCH /vessels/{id}` (name, capacity) |
| `vessels:location` | `PUT /vessels/{id}/location`, `POST /vessels/{id}/positions/{position_id}/correction` |
| `vessels:delete` | `DELETE /vessels/{id}` (soft delete) |
| `cargoes:read` | `GET /cargoes`, `GET /cargoes/{id}` |
| `cargoes:write` | `POST /cargoes`, `PATCH /cargoes/{id}`, `POST /cargoes/{id}/cancel` |
| `cargoes:status` | `PATCH /cargoes/{id}/status` |
| `tracking:read` | `GET /cargoes/{id}/tracking` |
| `tracking:write` | `POST /cargoes/{id}/tracking` (including corrections) |
| `facilities:read` | `GET /facilities`, `GET /facilities/{code}` |
| `facilities:write` | `POST /facilities`, `PATCH /facilities/{code}`, `POST /facilities/{code}/deactivate`, `POST /facilities/{code}/reactivate` |
| `cargoes:all` | Not a route: lifts the owner filter, so cargo routes see every client's cargo (Q28) |
| `internal:read` | Not a route: returns the internal view (exact coordinates, raw vessel positions, every history entry) instead of the customer view (Q34) |

| Role | All `*:read` | vessels:write | vessels:location | vessels:delete | facilities:write | cargoes:write | cargoes:status | tracking:write | cargoes:all | internal:read |
|---|---|---|---|---|---|---|---|---|---|---|
| `viewer` | ✓ | | | | | | | | | |
| `tracker` | ✓ | | ✓ | | | | ✓ | ✓ | ✓ | ✓ |
| `operator` | ✓ | | | | | ✓ | ✓ | ✓ | | |
| `fleet_admin` | ✓ | ✓ | ✓ | ✓ | ✓ | | | | ✓ | ✓ |
| `admin` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |

`viewer` and `operator` see and change only their own client's cargo (Q28), and get the customer view of locations and history (Q34).

### Why API keys and not JWT

Short answer: for **systems calling one API**, JWT costs more and gives back nothing we need today. It becomes the right tool when **people log in** or **several services** must verify the same caller (Q25 says when to add it).

**What each option is**
- **API key** (our choice): the client sends a random secret in every request; the API checks it against its in-memory copy of valid keys.
- **JWT**: the client first exchanges a `client_id` + `client_secret` for a signed token valid for a few minutes (OAuth2 client credentials), then sends that token; the API checks the signature and the expiry, without a lookup.

| Question | API keys (in memory) | JWT (own token endpoint) |
|---|---|---|
| Is there still a long-lived secret? | Yes: the key | **Yes: the client secret.** It needs the same table, hashing, expiry and rotation |
| Database calls per request | 0 | 0 (plus one token request every few minutes per client) |
| Revoke a client right now | Within 10 s | Only when its token expires (5–15 min), unless we add a denylist, which every replica must load: the same snapshot again |
| Extra parts to build and run | None | Token endpoint, signing keys and their rotation, key distribution (JWKS), clock-skew handling, the RFC 8725 checks (pin the algorithm; check `iss`, `aud`, `exp`, `typ`) |
| Main benefit | Simple; instant check | Many services verify the token **offline**, without asking the issuer |
| Do we get that benefit? | — | **No: there is one API.** Nothing else verifies our callers |
| Trying the API with curl | One header | Two calls: get a token, then call |

**Why the main objection to API keys doesn't apply**
- "Keys never expire": ours expire (90 days at most), can be rotated with overlap and revoked within 10 s.
- "A lookup on every request": ours don't do one; the key list is in memory.
- "No refresh": machine-to-machine OAuth doesn't use refresh tokens either; the client just asks for a new token (RFC 6749, section 4.4.3).

**What others do:** Stripe and Google Cloud use API keys to identify calling **systems**, and OAuth/JWT for **users**. GitHub uses browser login for people and tokens or apps for the API. Kong and Envoy check API keys from memory. Short token lifetimes are common (Auth0 machine tokens last 24 h by default), so a 10 s revocation is stricter than most.

**When we switch** (Q25)
- People log in → add JWT login through an identity provider, next to API keys.
- A second internal service must verify callers, or a partner requires OAuth → add a client-credentials token endpoint.
- Either way, only a new `Authenticator` is added; authorization and handlers read the same `Principal`.

**Sources:** RFC 6749 §4.4 (client credentials) · RFC 8725 (JWT best practices) · RFC 9068 (JWT access tokens) · [Stripe API keys](https://docs.stripe.com/keys) · [Google: when to use API keys](https://docs.cloud.google.com/endpoints/docs/openapi/when-why-api-key) · [GitHub authentication](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/about-authentication-to-github) · [Kong principals](https://developer.konghq.com/identity/principals/) · [Envoy API key filter](https://www.envoyproxy.io/docs/envoy/latest/configuration/http/http_filters/api_key_auth_filter) · [Auth0 revoking API access](https://auth0.com/docs/get-started/applications/revoke-api-access)

### Error handling across layers

Each layer has its own sentinel errors and knows only the sentinels of the layer below it. Errors are wrapped with `%w` on the way up, so `errors.Is` / `errors.As` work at the top; only the HTTP layer knows status codes.

| Layer | Sentinels it defines | What it does with errors from below |
|---|---|---|
| `pkg/apperr` (shared) | Kinds: `ErrNotFound`, `ErrConflict`, `ErrValidation`, `ErrPreconditionFailed`, `ErrUnavailable`, `ErrUnauthenticated`, `ErrForbidden`; type `*apperr.Error{Kind, Code, Detail, Fields}` with `Unwrap() → Kind` | — |
| Repository (`internal/infra/database`) | `database.ErrNotFound`, `database.ErrUniqueViolation`, `database.ErrFKViolation`, `database.ErrVersionMismatch`, `database.ErrLockTimeout` | Translates `pgx.ErrNoRows` and `pgconn.PgError` codes (`23505`, `23503`, `55P03`, …) into these, wrapping the original for the logs |
| Entity and service (`internal/entity`, `internal/service`) | Domain errors as `*apperr.Error` values, e.g. `entity.ErrInvalidTransition` (Kind `ErrConflict`, Code `cargo.invalid_transition`), `service.ErrOverCapacity` (Kind `ErrValidation`, Code `vessel.over_capacity`), `service.ErrVesselHasActiveCargo` (Kind `ErrConflict`) | Maps repository sentinels to domain errors (`database.ErrFKViolation` on cargo create → `cargo.vessel_not_found`) |
| HTTP (`internal/infra/webserver`) | — | `Handle(fn)` adapter: handlers return `error`; one `writeProblem` maps `Kind` → status with a lookup map, writes problem+json, logs 5xx with the cause. An unknown error becomes `500` with a generic message |

chi plugs into this through `r.NotFound` and `r.MethodNotAllowed` (both set to problem+json handlers) and our own recover middleware (chi's `middleware.Recoverer` replies in plain text). Request decoding uses one `Decode(r, &dst)` helper: body size limit, unknown fields → `400`, Zog field errors and values of the wrong JSON type → `422`.

### Assumptions (change one at its review gate if it is wrong)

- A1. IDs are UUIDv7, generated by the application only. Timestamps are `timestamptz`, stored and returned in UTC as RFC 3339.
- A2. Error format as in "API conventions", including nginx-generated errors.
- A3. Business records are never physically deleted (Q26). Cargo is closed as `delivered` or `cancelled`, never deleted (the README explains why). A vessel is **soft-deleted**: `DELETE /vessels/{id}` sets `deleted_at` and `deleted_by`, and is refused with `409 vessel.has_active_cargo` while any cargo on board is `pending` or `in_transit`. A deleted vessel stays readable by id, is hidden from `GET /vessels` unless `?include_deleted=true`, can't receive cargo, reassignments or positions (`422`/`409 vessel.deleted`), and its name can be reused. A second delete returns `404`. Its position log and history stay; all FKs to vessels are `ON DELETE RESTRICT`.
- A4. Tracking entries and vessel positions can only be added. Triggers reject `UPDATE`, `DELETE` and `TRUNCATE`. A wrong entry is fixed by a **correction**: a new row that points to the wrong one (`corrects_id`) and carries a required `note` with the reason. The history returns both; the wrong one is marked `corrected_by` so clients can hide it.
- A5. Capacity is in tonnes (stated in the README). The total weight of cargo that is `pending` or `in_transit` on a vessel must stay within its capacity (cancelling or delivering frees it) (`422` otherwise). The check takes a lock on the vessel row (`FOR UPDATE`) and runs on: cargo create, reassignment, weight change, and a vessel capacity decrease. Weight can change only while the cargo is `pending`.
- A6. A location is latitude (−90..90) and longitude (−180..180) stored as `numeric(9,6)`, both or neither, plus an optional `facility_code` (Q21). A row with a `facility_code` always has coordinates: a location sent with only a facility takes the facility's coordinates; a location with only coordinates means "at sea". Enforced with CHECKs and an FK. JSON: one nested object, identical on vessels, positions and tracking entries (the customer view leaves out latitude and longitude, Q34): `"location": {"latitude": -23.960833, "longitude": -46.333333, "facility_code": "BRSSZ"}` or `null`. Responses carry the code only, not the facility name.
- A7. A vessel location change appends one row to `vessel_positions` and writes no tracking entries. A cargo's history is its tracking entries plus its vessel's positions recorded while it was `in_transit`, returned with `source = vessel_position`. Each tracking entry stores the `vessel_id` that carried the cargo at that moment. An automatic entry takes its location from the vessel's current location. Tracking entries are rejected (`409`) on `delivered` cargo.
- A8. All endpoints require a valid API key and the route's permission, except `/livez`, `/readyz` and `/docs`. `/metrics` is never exposed through nginx (`deny`); Prometheus scrapes each replica and the worker directly on the internal network. Exempt paths skip the per-key rate limit but keep the per-IP one.
- A9. `recorded_at` on tracking entries and vessel positions is set by the server (`now()`), never by the client. History order is the order the system received the facts. Clients that need the time a device took a reading can put it in `note`.
- A10. A cargo's description can change while it is `pending` or `in_transit`. Its weight, vessel, origin and destination can change only while it is `pending`.
- A11. Vessel names are unique ignoring case (`"Aurora"` and `"aurora"` clash, `409`).

## Open questions

Raised and not decided yet. Each one changes the API, so it is settled before the wave named.

| Question | Today | Decide before |
|---|---|---|
| Should a customer list only the vessels that carry its cargo? | Every client lists every vessel (Q28) | Wave 2.1 |
| Should the admin area read the audit trail (`cargo_events`) and outbox lag through the API? | Database or Grafana only | Wave 2.5 |
| Should a vessel deleted by mistake be restorable? | Soft delete has no way back (A3) | Wave 2.1 |
| Which booking references and report IDs survive a timeout, client restart and file resubmission? Do partners need the original successful response on retry, or is finding the existing record sufficient? | Optional `Idempotency-Key` and 24 h response replay on the two POST routes (Q16) | Wave 2.4 |
| How long are door coordinates (a person's home) kept, and are they anonymised after delivery? | Kept forever, like all history | Wave 2.2 |

## Further points (not planned in any wave)

Notes for running gofloat beyond Docker Compose. Nothing here is built; each point is a direction to take when the need appears.

### When to revisit asynchronous ingestion

- **Partner bulk imports.** Revisit when a partner accepts delayed, per-item outcomes. A separate import endpoint could return `202` with an import ID after durable acceptance. The worker would apply the same booking rules and expose each item's result for reconciliation.
- **Vessel position feeds.** Before queueing reports, define which timestamp determines a position's place in cargo history (A7, A9) and how late reports affect the vessel's current location. A report received before delivery and processed afterward should still appear on the correct journey.
- **Bursty traffic.** The assumptions of 200 requests/s at peak and 80% reads imply about 40 writes/s across all routes. This is a planning estimate. Benchmark write p95 and vessel-lock wait with bookings spread across vessels and concentrated on one busy vessel. Consider buffering if bursts exceed an agreed write latency target and the measured backlog drains within the partner's freshness budget. Sustained contention on one vessel still requires work on the database write path.

### Scaling ingestion and consumption apart

- One repo, one Go module, one image, two binaries: `cmd/api` takes the writes (cargo, tracking entry and outbox row in one transaction), `cmd/worker` runs the outbox relay, the Kafka consumer and the cleanup jobs. They share entities, repositories, migrations and the event format, so a change to the event lands in one pull request with the producer, the consumer and their tests.
- Each binary scales on its own signal:

| What you observe | What to do |
|---|---|
| HTTP latency rises, the API is saturated, Postgres has headroom | Add API replicas |
| Consumer lag grows, outbox lag stays low | Add consumer replicas, up to the topic's partition count (more sit idle), if Postgres has write capacity |
| The oldest unpublished outbox row gets older | Look at the relay and Kafka: only one relay publishes (advisory lock), so more relay replicas give failover, not throughput |

- Every replica takes from the same Postgres connection budget (see "Overload on one instance" under "Running several instances"); check it before adding replicas of either kind.
- If the consumer later needs its own resource limits or rollout schedule, run the relay and the consumer as separate deployments of the same `worker` binary (for example with env toggles), not as a separate repo. A separate repo makes sense only if another team owns the consumer with its own database; the Kafka topic is then the contract between them.

### Kubernetes deployment

- CI builds one image tagged with the commit SHA. A migration Job runs `migrate up` before the rollout.
- Two Deployments run that image with different commands: `api` (behind a Service and Ingress, HPA on CPU or p95 latency) and `worker` (no Service, scaled on consumer lag, for example with a KEDA Kafka scaler, `maxReplicas` at most the partition count). Either can roll out alone by bumping its image tag.
- During a rollout old and new versions run side by side, so:
  - Migrations are backward compatible (expand, then contract in a later release: add a column, use it, drop the old one later).
  - The consumer and audit recovery path must read payload versions still present in Kafka or in unaudited outbox rows, which can survive beyond the seven-day Kafka retention. Add fields; do not rename or remove them; bump the event `type` for a real shape change.
- Shutdown: `terminationGracePeriodSeconds: 20` matches the 19 s budget (Drain + Grace + Closers). Kubernetes Services do not fail over on `ECONNREFUSED` the way nginx does, so the API needs a `preStop` sleep of about 3 s, which takes over the job of `DrainDelay`.
- The relay's advisory lock already covers several worker pods: one publishes, the others stand by.

### Cases the model does not handle yet

The domain covers the normal path: booked, on board, delivered, or cancelled before departure. These cases are known and left out on purpose; each would need its own status, event or entity when it is needed.

| Case | What happens today | What it would need |
|---|---|---|
| A vessel is lost, sunk or damaged | Its cargo stays `in_transit` forever; the vessel can't be soft-deleted while it carries active cargo | A vessel incident record and a `lost` (or `written_off`) cargo status, with its own event |
| Contact with a vessel is lost | Positions simply stop; nothing flags it | An alert on "no position for X hours" from the position log |
| Cargo is lost, stolen or damaged | No way to record it except a manual tracking note | An incident on the cargo and a final status other than `delivered` |
| Delivery fails (nobody at the door) or goods return to origin | Only `delivered` exists as an end | A `delivery_failed` entry and a return leg |
| Cargo moves to another vessel mid-route (transshipment) | The vessel can change only while `pending` | Legs: a cargo with several vessel legs, each with its own load and discharge |
| Collection and last-mile legs by truck, rail or air | Recorded only as tracking entries | Multimodal legs with their own carrier and status |
| Customs hold, partial delivery, split shipments | Not modelled | Hold status, quantities per delivery, child cargoes |
| Door coordinates as personal data | Stored with the cargo forever | A retention rule and anonymisation after delivery (open question above) |
