# gofloat: Roles

Who acts on the system, why, and what each one is allowed to do. Requirements ([`requirements.md`](requirements.md)) and use cases ([`use-cases.md`](use-cases.md)) name these roles as their actors.

The challenge names no roles. API callers get one of **five roles** (Q22 in [`decisions.md`](decisions.md)); the other roles below are system processes and the person who runs the system, not API permissions. Roles limit what a client can **do**, and, for customer systems, what it can **see**: only its own cargo (Q28), no exact coordinates, and only the history meant for it (Q34).

**Diagrams:**
- [How a request gets in](assets/diagrams/auth-request-flow.html): four questions in order (within limits? who are you? may you do it? does the data pass?), what each one looks at, and what the client gets back when the answer is no.
- [Life of an API key](assets/diagrams/auth-key-lifecycle.html): the stages of a key, from created to active, expiring, replaced, revoked or expired.

---

## Summary

| Role | Kind | Purpose | Reaches the system through |
|---|---|---|---|
| `viewer` | API client | Reads vessels, cargoes, history and facilities | HTTP API via nginx, with an API key |
| `tracker` | API client | Reports movements: vessel locations, cargo status, tracking entries | HTTP API |
| `operator` | API client | Books and manages cargo through its whole life | HTTP API |
| `fleet_admin` | API client | Manages the fleet and the facilities: registers, edits, moves and removes vessels; adds, edits and deactivates facilities | HTTP API |
| `admin` | API client | Everything an API client can do (demo, support) | HTTP API |
| Outbox relay | Internal process (worker) | Publishes cargo status events from the database to Kafka | Postgres + Kafka |
| Event consumer | Internal process (worker) | Records published events in the audit table | Kafka + Postgres |
| Maintenance job | Internal process (worker) | Removes expired idempotency records, and published outbox rows past `OUTBOX_RETENTION` that the audit holds (FR-37) | Postgres |
| Platform team | Person | Runs and configures the system; creates and revokes API keys | Docker Compose, `make`, CLI subcommands, Grafana/Jaeger |

---

## API client roles

Every API client is a row in `api_clients` with exactly one role, and holds one or more keys (`X-API-Key: gf_<env>_<key_id>_<secret><checksum>`, for example `gf_live_…`). Keys identify systems, not people; if people ever log in, they get a separate login path (Q25). Why keys and not JWT: see [`decisions.md`](decisions.md#why-api-keys-and-not-jwt). Every route requires a permission; reads too (default deny). The full permission → route table is in [`decisions.md`](decisions.md#roles-and-permissions).

| Permission | viewer | tracker | operator | fleet_admin | admin |
|---|---|---|---|---|---|
| `vessels:read`, `cargoes:read`, `tracking:read`, `facilities:read` | ✓ | ✓ | ✓ | ✓ | ✓ |
| `vessels:write` (create; edit name, capacity) | | | | ✓ | ✓ |
| `vessels:location` (report or correct a vessel's position) | | ✓ | | ✓ | ✓ |
| `vessels:delete` (soft delete: marks the ship out of service) | | | | ✓ | ✓ |
| `facilities:write` (add, edit, deactivate and reactivate facilities: ports, terminals, warehouses, depots) | | | | ✓ | ✓ |
| `cargoes:write` (create; edit description, weight, vessel; cancel) | | | ✓ | | ✓ |
| `cargoes:status` (pending → in transit → delivered) | | ✓ | ✓ | | ✓ |
| `tracking:write` (add or correct a tracking entry) | | ✓ | ✓ | | ✓ |
| `cargoes:all` (see every client's cargo, not only its own) | | ✓ | | ✓ | ✓ |
| `internal:read` (exact coordinates, raw vessel positions, full history; without it: facility only, milestones, customer entries) | | ✓ | | ✓ | ✓ |

**Whose cargo:** a cargo belongs to the client that created it. `viewer` and `operator` are customer systems: they see and change only their own cargo, and someone else's cargo answers `404` as if it didn't exist. `tracker`, `fleet_admin` and `admin` are the platform's own systems and see all. Vessels and public facilities are shared by everyone; a client's private facility (a warehouse, a depot) is seen only by that client and the platform (Q21, Q28).

**What they see (Q34):** customer systems get the customer view. A location shows only the facility (or "at sea"), never coordinates. A cargo's history shows milestones: created, status changes, arrivals at and departures from facilities, and the tracking entries meant for the customer (its own, or platform entries marked `visibility = customer`), with corrections shown only in their latest version. The platform's systems (`internal:read`) see the internal view: exact coordinates, raw vessel positions and every entry.

### viewer
- **Typical client:** a dashboard or a customer portal.
- **Purpose:** look things up without any risk of changing them.
- **Can:** read vessels, cargoes, tracking history, facilities.
- **Cannot:** any write (`403`).

### tracker
- **Typical client:** a port system, a carrier system, an AIS feed.
- **Purpose:** report what physically happens: a ship moved, a cargo left or arrived, a cargo was seen somewhere.
- **Can:** everything `viewer` can; report and correct vessel positions (`PUT /vessels/{id}/location`, position corrections); change cargo status (including marking it delivered, which is final and emits an event); add tracking entries.
- **Cannot:** create, edit or delete vessels; create or edit cargo.

### operator
- **Typical client:** the booking or operations system.
- **Purpose:** own the cargo's commercial life: register it, correct it, assign it to a vessel, move its status.
- **Can:** everything `viewer` can; create, edit and cancel cargo; change cargo status; add and correct tracking entries.
- **Cannot:** create, edit, move or delete vessels.

### fleet_admin
- **Typical client:** the fleet management system.
- **Purpose:** keep the fleet register and the list of facilities correct.
- **Can:** everything `viewer` can; create and edit vessels; report vessel locations; delete vessels (soft delete; refused while cargo on board is pending or in transit); add, edit, deactivate and reactivate facilities.
- **Cannot:** create or edit cargo, change cargo status, add tracking entries.

### admin
- **Typical client:** the demo key, support staff.
- **Purpose:** do anything an API client can, for demos and fixes.
- **Can:** every permission.

### Common to all API roles
- **Cannot:** delete cargo or tracking entries, edit history, move a status backwards (nobody can, by design); reach `/metrics` or any internal service; manage keys (that is the platform team's CLI).
- **Identity:** each request is tied to a client name, role and `key_id`, written to every log line. Idempotency records belong to the client, so they survive key rotation.
- **Limits:** per-key and per-IP rate limits at nginx (`429`).
- **Errors:** an invalid, revoked or expired key gets one generic `401`; a missing permission gets `403 auth.forbidden`.

---

## Outbox relay

**Who:** a loop inside the `worker` process. Only one relay is active at a time (it holds a Postgres advisory lock); other worker replicas wait as stand-ins.

**Purpose:** make sure every cargo status change reaches Kafka at least once and in order per cargo, even if Kafka was down when the change happened.

**Can:** read committed, unpublished `outbox` rows, publish them to `cargo.status_changed` keyed by `cargo_id`, and mark them published after broker acknowledgement. The API can confirm cargo writes while the relay waits for Kafka.

**Cannot:** change business data (cargoes, vessels, tracking).

---

## Event consumer

**Who:** a Kafka consumer group inside the `worker` process.

**Purpose:** fulfil the challenge's bonus: listen for status events, log them, and store them in `cargo_events`.

**Can:** insert into `cargo_events` (duplicates ignored by `event_id`), commit Kafka offsets, send unreadable messages to the dead-letter topic.

**Cannot:** change business data.

---

## Maintenance job

**Who:** a periodic job inside the `worker` process.

**Purpose:** delete technical rows whose job is done (Q26). Correctness never depends on it.

**Can:**
- delete expired `idempotency_keys` rows (an expired row is already treated as absent);
- delete aged, published `outbox` rows in batches after verifying each matching `event_id` in `cargo_events` (FR-37).

Nothing else: business data is never deleted.

---

## Platform team (person)

**Who:** the developer or evaluator running the stack.

**Purpose:** start, configure, inspect and stop the system, and control who can call the API.

**Does:**
- `make docker-run` / `make docker-run-obs` / `make docker-down`
- Investigates missing audit events and follows the [audit recovery procedure](decisions.md#event-retention-and-recovery-q7-q8-q26) when the audit group falls behind Kafka retention.
- Sets `.env` (database, Kafka, limits, `AUTH_REFRESH_INTERVAL`)
- Runs migrations and seed (automatic in compose; `make migrate-up`, `make seed` locally). The seed creates one demo client per role with fixed demo keys, documented in `.env.example` and the README
- Manages API access with CLI subcommands (UC-11):
  - `api client create --name <name> --role <role>`
  - `api client disable --name <name> --by <your name>` (cuts every key of that client at the next reload; records who did it)
  - `api key create --client <name> --ttl <duration>` (default and maximum 90 days; the key is printed once and never stored in clear)
  - `api key revoke <key_id> --by <your name>`
- Watches Grafana dashboards and Jaeger traces; reads structured logs

**Has no API role:** to call the API, the platform team uses a key like any API client.
