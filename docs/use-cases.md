# gofloat: Use cases

How each role ([`roles.md`](roles.md)) uses the system, step by step, with every error path and its HTTP code. Requirement IDs refer to [`requirements.md`](requirements.md); entities are described in [`entities.md`](entities.md).

Common to every API use case (not repeated below):

| Step | Failure | Result |
|---|---|---|
| nginx receives the request | Over the per-key or per-IP rate limit | `429` + `Retry-After` |
| nginx receives the request | Body over 1 MiB | `413` |
| API accepts the request | Instance at its in-flight limit, or shutting down | `503` + `Retry-After` |
| API checks the key (in-memory snapshot, no database call) | Missing, malformed, unknown, revoked or expired key, or disabled client | `401` (one generic body, `WWW-Authenticate: ApiKey realm="gofloat"`) |
| API checks the route's permission | The key's role lacks it | `403` `auth.forbidden` |
| API loads a cargo (any `/cargoes/{id}…` route) | The cargo belongs to another client and the key's role lacks `cargoes:all` (Q28) | `404`, the same answer as a cargo that doesn't exist |
| API decodes the body | Malformed JSON or unknown field | `400` |
| API runs the request | Unexpected failure | `500` with a generic message and `request_id` |

All paths are under `/api/v1`.

---

## UC-01 Register a vessel

- **Actor:** `fleet_admin` or `admin`
- **Permission:** `vessels:write`
- **Goal:** add a ship that can carry cargo
- **Requirements:** FR-01, FR-05, FR-24
- **Preconditions:** none

**Main flow**
1. Client sends `POST /vessels` with `name`, `capacity_tonnes` and optionally `location`.
2. The system validates the input.
3. In one transaction, the system creates the vessel (version 1) and, if a location was given, its first position. A location sent with only a facility code takes the facility's coordinates.
4. The system returns `201` with the vessel, `Location: /api/v1/vessels/{id}` and `ETag: "1"`.

**Alternate flows**
- 1a. Retry after a lost response → the name is now taken, so the retry gets `409 vessel.name_taken` and nothing new is created; the client finds the vessel with `GET /vessels`. No `Idempotency-Key` here (Q16).

**Errors**

| When | Result |
|---|---|
| A field breaks a validation rule (e.g. capacity ≤ 0, only latitude given) | `422` with per-field errors |
| Unknown facility code | `422` `location.facility_not_found` |
| Name already used, ignoring case | `409` `vessel.name_taken` |

**Postconditions:** the vessel exists; its position log has one row if a location was given.

---

## UC-02 Update a vessel's details (name, capacity)

- **Actor:** `fleet_admin` or `admin`
- **Permission:** `vessels:write`
- **Goal:** keep a ship's register data correct
- **Requirements:** FR-03, FR-04, FR-14, FR-26
- **Preconditions:** the vessel exists; the client has its current `ETag` (from `GET /vessels/{id}`)

**Main flow**
1. Client sends `PATCH /vessels/{id}` with `If-Match: "<version>"` and any of `name`, `capacity_tonnes`.
2. The system validates the input.
3. In one transaction, the system locks the vessel row and checks the version.
4. If capacity decreased, the system checks it still covers the weight of the vessel's `pending` and `in_transit` cargo.
5. The system saves the vessel with version + 1 and returns `200` with the vessel and the new `ETag`.

**Errors**

| When | Result |
|---|---|
| Vessel not found | `404` |
| Validation failure, or a `location` field in the body (unknown field) | `400` / `422` |
| No `If-Match` | `428` |
| `If-Match` doesn't match the current version | `412` (client re-reads and retries) |
| New name already used | `409` `vessel.name_taken` |
| Vessel deleted | `409` `vessel.deleted` |
| New capacity below the weight on board | `422` `vessel.capacity_below_load` |

**Postconditions:** the vessel is updated.

---

## UC-12 Report a vessel's location

- **Actor:** `tracker`, `fleet_admin` or `admin` (for example a port system or an AIS feed)
- **Permission:** `vessels:location`
- **Goal:** record where a ship is now
- **Requirements:** FR-04, FR-05, FR-17
- **Preconditions:** the vessel exists

**Main flow**
1. Client sends `PUT /vessels/{id}/location` with a `location` object (coordinates, a facility code, or both). `If-Match` is optional: position reports are new facts, so a feed doesn't have to read the vessel first (Q24).
2. The system validates the input; a facility-only location takes the facility's coordinates.
3. In one transaction, the system locks the vessel row (and checks the version if `If-Match` was sent).
4. If latitude, longitude or facility code differs from the current location, the system updates the vessel (version + 1) and appends a position to its log; otherwise nothing changes.
5. The system returns `200` with the vessel and its `ETag`.

**Errors**

| When | Result |
|---|---|
| Vessel not found | `404` |
| Missing or `null` location, or validation failure | `422` |
| Unknown facility code | `422` `location.facility_not_found` |
| `If-Match` sent and stale (and the location differs) | `412` |
| Vessel deleted | `409` `vessel.deleted` |

**Alternate flows**
- 4a. The same report again (for example re-sent by nginx after a timeout): the location is already the vessel's, so nothing changes and the vessel comes back with `200`, whatever the `If-Match` (Q36).

**Postconditions:** the vessel's current location is updated; the change is in its position log and appears in the history of its in-transit cargo (UC-08).

---

## UC-03 Delete a vessel (soft delete)

- **Actor:** `fleet_admin` or `admin`
- **Permission:** `vessels:delete`
- **Goal:** take a ship out of service (sold, scrapped, registered by mistake) without losing any history
- **Requirements:** FR-06, FR-26, FR-36
- **Preconditions:** the vessel exists and is not deleted; the client has its current `ETag`

**Main flow**
1. Client sends `DELETE /vessels/{id}` with `If-Match`.
2. In one transaction, the system locks the vessel, checks the version, and checks that no cargo on board is `pending` or `in_transit`.
3. The system sets `deleted_at = now()` and `deleted_by = <the client>`, version + 1. Nothing is physically removed.
4. The system returns `204`.

**Alternate flows**
- 4a. The same `DELETE` again (re-sent by nginx, or by the client after a lost answer): the vessel was deleted by this client at the version after its `If-Match`, so the system returns `204` again and changes nothing (Q36).

**Errors**

| When | Result |
|---|---|
| Vessel not found, or already deleted (other than 4a) | `404` |
| No `If-Match` / stale version | `428` / `412` |
| Cargo on board is `pending` or `in_transit` | `409` `vessel.has_active_cargo` (reassign, deliver or cancel it first) |

**Postconditions:** the vessel is hidden from `GET /vessels` (shown with `?include_deleted=true`), still returned by `GET /vessels/{id}` with `deleted_at` and `deleted_by`; its past cargo, positions and history are unchanged; new cargo, reassignment or positions to it are refused with `vessel.deleted`; its name can be reused.

---

## UC-04 Create a cargo

- **Actor:** `operator` or `admin`
- **Permission:** `cargoes:write`
- **Goal:** register goods to be shipped on a vessel
- **Requirements:** FR-07, FR-08, FR-14, FR-24, FR-27, FR-38
- **Preconditions:** the target vessel exists

**Main flow**
1. Client sends `POST /cargoes` with `description`, `weight_tonnes`, `vessel_id`, `origin` and `destination` (each a facility, coordinates, or both).
2. The system validates the input.
3. In one transaction, the system locks the vessel row and checks that the vessel's `pending` and `in_transit` load plus this weight stays within capacity, and that the vessel is not deleted (`422 vessel.deleted`).
4. The system creates the cargo as `pending` (version 1), owned by the calling client (`owner_client_id`, Q28). Starting in Wave 2.3, the same transaction adds a `created` tracking entry at the cargo's origin.
5. After the transaction commits, the system returns `201` with the cargo, `Location` and `ETag: "1"`.

**Alternate flows**
- 1a. Starting in Wave 2.4, retry with the same optional `Idempotency-Key` as in UC-09.
- 3a. Two creates race for the last capacity of a vessel → the vessel lock serialises them; the second sees the first's weight and may fail with `422`.

**Errors**

| When | Result |
|---|---|
| Validation failure | `422` |
| `vessel_id` doesn't exist | `422` `cargo.vessel_not_found` |
| Missing or invalid origin or destination | `422` `validation.failed` |
| Facility unknown or invisible to the caller or owner | `422` `location.facility_not_found` |
| Facility visible to both and deactivated | `422` `location.facility_inactive` |
| Weight over the vessel's remaining capacity | `422` `vessel.over_capacity` |

**Postconditions:** the cargo exists as `pending` and its capacity is reserved.

---

## UC-05 Change a cargo's status

- **Actor:** `tracker`, `operator` or `admin`
- **Permission:** `cargoes:status`
- **Goal:** record that a cargo left (`in_transit`) or arrived (`delivered`)
- **Requirements:** FR-12, FR-13, FR-19, FR-26
- **Preconditions:** the cargo exists; the client has its current `ETag`

**Main flow**
1. Client sends `PATCH /cargoes/{id}/status` with `{"status": "in_transit"}` and `If-Match`.
2. The system validates the value.
3. In one transaction, the system locks the cargo, checks the version and the transition (forward only).
4. The system updates the status (version + 1), writes a `status_change` tracking entry at the vessel's current location, and writes an outbox event `{event_id, cargo_id, old_status, new_status, occurred_at}`.
5. The system returns `200` with the cargo and the new `ETag`.
6. Later, the event goes to Kafka and into `cargo_events` (UC-10).

**Alternate flows**
- 5a. The response is lost and the client retries with the old `ETag` → `412`; the client does `GET /cargoes/{id}`, sees the new status and stops.

**Errors**

| When | Result |
|---|---|
| Cargo not found | `404` |
| Unknown status value | `422` |
| No `If-Match` / stale version | `428` / `412` |
| Transition not allowed (backwards, skipping a step, same status, or from `delivered` / `cancelled`) | `409` `cargo.invalid_transition` |
| `status: "cancelled"` sent here | `422` (use UC-13) |

**Postconditions:** status, history and outbox agree; nothing is saved if any part fails.

---

## UC-06 Edit a cargo (description, weight, reassignment)

- **Actor:** `operator` or `admin`
- **Permission:** `cargoes:write`
- **Goal:** correct a cargo's details or move it to another ship before departure
- **Requirements:** FR-11, FR-14, FR-26
- **Preconditions:** the cargo exists; the client has its current `ETag`

**Main flow**
1. Client sends `PATCH /cargoes/{id}` with `If-Match` and the fields to edit: `description`, `weight_tonnes`, `vessel_id`, `origin` or `destination`.
2. The system validates the input.
3. In one transaction, the system locks the cargo and checks the version and which fields its status allows.
4. If weight or vessel changes, the system locks the (new) vessel and checks its capacity.
5. The system saves the cargo (version + 1) and returns `200` with the new `ETag`.

**Errors**

| When | Result |
|---|---|
| Cargo not found | `404` |
| Validation failure | `422` |
| No `If-Match` / stale version | `428` / `412` |
| Weight, vessel or endpoint change outside `pending` | `409` `cargo.not_editable` |
| Description change on closed cargo (`delivered` or `cancelled`) | `409` `cargo.not_editable` |
| New vessel doesn't exist | `422` `cargo.vessel_not_found` |
| New vessel is soft-deleted | `422` `vessel.deleted` |
| Over capacity on the (new) vessel | `422` `vessel.over_capacity` |

**Postconditions:** the cargo is updated; earlier tracking entries still show the vessel that carried it at the time.

---

## UC-07 Add a tracking entry

- **Actor:** `tracker`, `operator` or `admin` (for example a port or carrier system reporting a movement)
- **Permission:** `tracking:write`
- **Goal:** record where a cargo is now
- **Requirements:** FR-16, FR-18, FR-27
- **Preconditions:** the cargo exists and is not `delivered`

**Main flow**
1. Client sends `POST /cargoes/{id}/tracking` with `location` (required), optional `note` and optional `visibility` (`internal` or `customer`; ignored and set to `customer` when the cargo's owner writes it) (optionally `Idempotency-Key`).
2. The system validates the input and, in the entry's transaction, checks the facility named in `location` and keeps it locked until the commit, so a deactivation at the same moment cannot pass it by (Q42).
3. The system adds an entry with `source = manual`, the cargo's current status and vessel, and `recorded_at = now`.
4. The system returns `201` with the entry.

**Errors**

| When | Result |
|---|---|
| Cargo not found | `404` |
| Validation failure | `422` |
| Missing location | `422` |
| Unknown facility code | `422` `location.facility_not_found` |
| Deactivated facility | `422` `location.facility_inactive` |
| Cargo is `delivered` or `cancelled` | `409` `tracking.cargo_closed` |
| Idempotency errors | as in UC-09 |

**Postconditions:** the history has one more entry; no earlier entry changed.

---

## UC-08 Read a cargo's movement history

- **Actor:** any API role
- **Permission:** `tracking:read`
- **Goal:** see everything that happened to a cargo, in order
- **Requirements:** FR-17, FR-28
- **Preconditions:** the cargo exists

**Main flow**
1. Client sends `GET /cargoes/{id}/tracking?limit=20`.
2. The system reads the cargo's tracking entries and, for the time the cargo was `in_transit`, its vessel's positions.
3. The system returns `200` with `{data: [...], next_cursor}`, oldest first; each item has a `source` (`created`, `manual`, `status_change`, `vessel_position`) and a `location` (`null` on an automatic entry written while the vessel had no location).
   Without `internal:read` (customer systems) the system returns the customer view instead (Q34): locations show only the facility, vessel positions become `arrival` / `departure` items, only `customer` entries are listed, and a corrected entry shows only in its latest version.
   A page holds at most `limit` items, except that one vessel position can give both a departure and an arrival, so a page can hold `limit + 1`; in the customer view a page can also hold fewer than `limit` items while `next_cursor` is set, as positions at sea give none (Q43).
4. Client repeats with `cursor=<next_cursor>` until `next_cursor` is `null`.

**Errors**

| When | Result |
|---|---|
| Cargo not found | `404` |
| Invalid `limit` or `cursor` | `422` `validation.failed` |

**Postconditions:** none (read only).

---

## UC-09 Retry a request safely

- **Actor:** any API role allowed to make the original POST
- **Permission:** the original route's permission, checked again on every retry
- **Goal:** starting in Wave 2.4, retry `POST /cargoes` or `POST /cargoes/{id}/tracking` after a timeout or network error without creating a duplicate (Q16). Cargo cancellation uses the version check in UC-13.
- **Requirements:** FR-27
- **Preconditions:** the first attempt was sent with an `Idempotency-Key` that the client generated for this one operation

**Main flow**
1. Client sends the same POST with the same key and the same body. The key names the operation, not the content: a second, identical cargo is a new operation with a new key and is created normally.
2. The system finds the key for this client and path, with the same body hash, not expired.
3. The system returns the stored response (status, `Location`, `ETag`, body) without running the operation again.

**Alternate flows**
- 2a. The first attempt failed (4xx/5xx) or never committed → no key is stored; the retry runs as a new request.
- 2b. The first attempt is still running → the retry waits up to 2 s for the key claim. If the first commits, the retry replays its response. If it rolls back, the retry can claim the key. If the claim times out, the retry receives `409` `idempotency.in_progress` + `Retry-After`.
- 2c. A fresh key is claimed and the booking waits on a busy vessel → the booking uses the normal business lock timeout.
- 2d. The key expired (over 24 h) → the retry runs as a new request.

**Errors**

| When | Result |
|---|---|
| Same key, different body | `422` `idempotency.key_reused` |
| Key longer than 255 characters or not printable ASCII | `400` |

**Postconditions:** at most one resource exists per client, path and key.

---

## UC-10 Process a cargo status event

- **Actors:** outbox relay, event consumer
- **Goal:** publish each status change and record it in the audit table
- **Requirements:** FR-19, FR-20, FR-21, FR-22
- **Preconditions:** UC-05 (status change) or UC-13 (cancellation) committed an outbox event

**Main flow**
1. The relay (holding the advisory lock) reads unpublished outbox rows in order.
2. The relay publishes each to `cargo.status_changed`, keyed by `cargo_id`.
3. After Kafka acknowledges, the relay marks the rows published.
4. The consumer receives the event, logs it and inserts it into `cargo_events`.
5. After the insert commits, the consumer commits the Kafka offset.

**Alternate flows**
- 2a. Kafka is down → rows stay unpublished; the relay retries; nothing is lost (outbox lag rises on the dashboard).
- 3a. The relay crashes after publishing but before marking → the event is published again; step 4 ignores the duplicate by `event_id`.
- 4a. Duplicate delivery → the insert does nothing; the offset is committed.
- 4b. Database error → the consumer retries with backoff and doesn't commit the offset.
- 4c. Message can't be parsed → it goes to the dead-letter topic and the offset is committed.
- 4d. If the consumer outage exceeds Kafka retention, the platform team restores missing audit events from retained published outbox rows and resumes the group using the [recovery procedure](decisions.md#event-retention-and-recovery-q7-q8-q26).
- 1a. Another worker replica is running → it doesn't hold the lock and waits; it takes over if the active relay stops.

**Postconditions:** exactly one `cargo_events` row per status change. Cleanup can remove its outbox row once the post-publication retention period also elapses.

---

## UC-13 Cancel a cargo

- **Actor:** `operator` or `admin`
- **Permission:** `cargoes:write`. An operator can cancel its own cargo. An admin's `cargoes:all` allows cancellation across owners.
- **Goal:** drop a booking that won't ship, and free the ship's capacity
- **Requirements:** FR-14, FR-26, FR-34, FR-36
- **Preconditions:** the cargo exists and is `pending`; the client has its current `ETag`

**Main flow**
1. Client sends `POST /cargoes/{id}/cancel` with `If-Match`. Wave 2.2 accepts no cancellation reason (D-0016).
2. In one transaction, the system locks the cargo, checks the version and that the status is `pending`.
3. The system sets the status to `cancelled`, increments the version and sets `updated_by` to the calling client.
4. After commit, the system returns `200` with the cargo and the new `ETag`. An immediate replacement booking can use the freed capacity.

Wave 2.3 adds the cancellation tracking entry and outbox row to the same transaction.

**Errors**

| When | Result |
|---|---|
| Cargo missing or outside the caller's owner scope | `404` |
| Missing `If-Match` | `428` `precondition.required` |
| Invalid or stale `If-Match` | `412` `precondition.failed` |
| A `note` or `reason` field, even empty | `400` `request.malformed` |
| Cargo is not `pending` | `409` `cargo.invalid_transition` |

**Postconditions:** the final cargo stays readable with both endpoints and appears in lists filtered by `status=cancelled`. Its weight is available for another booking.

---

## UC-14 Correct a wrong tracking entry or vessel position

- **Actor:** for entries: `tracker`, `operator` or `admin` (`tracking:write`); for positions: `tracker`, `fleet_admin` or `admin` (`vessels:location`)
- **Goal:** fix a report that was wrong (wrong port, wrong coordinates) without erasing it
- **Requirements:** FR-17, FR-18, FR-35, FR-36
- **Preconditions:** the wrong row exists and has not been corrected yet

**Main flow (tracking entry)**
1. Client sends `POST /cargoes/{id}/tracking` with the right `location`, `corrects_id: <wrong entry>` and a `note` with the reason.
2. The system checks the wrong entry belongs to this cargo, is one the caller may see (a customer system sees only `customer` entries, Q34), is a `manual` entry and isn't corrected yet.
3. The system adds an entry with `source = correction`, the wrong entry's visibility and the wrong entry's `recorded_at`: it describes the same moment (Q41).
4. The system returns `201`. In history both rows appear, the correction right after the wrong one, which carries `corrected_by`.

**Main flow (vessel position)**
1. Client sends `POST /vessels/{id}/positions/{position_id}/correction` with the right `location` and a `note`.
2. The system adds a position row with `corrects_id` and the wrong position's `recorded_at` (Q41), so it stands right after the wrong one in the position log and in the cargo histories; only if the wrong one was the vessel's latest, the vessel's current location is updated too (version + 1) and the correction is its latest position.
3. The system returns `201`.

**Errors**

| When | Result |
|---|---|
| Wrong row not found, or not of this cargo / vessel | `404` (`tracking.not_found`, or `position.not_found` for a vessel position) |
| A customer system names an `internal` entry | `404` `tracking.not_found`, the same answer as an unknown id, so the entry's existence does not leak (Q34) |
| Vessel deleted | `409` `vessel.deleted` |
| Missing `note` or location | `422` |
| Trying to correct an automatic entry (`created`, `status_change`) | `422` `tracking.not_correctable` (correct the vessel position instead) |
| Already corrected | `409` `tracking.already_corrected` / `position.already_corrected` |

**Postconditions:** nothing was changed or removed; the history shows what was reported, what replaced it, by whom and why. Corrections are allowed on any cargo status, `delivered` included.

---

## UC-15 Manage facilities

- **Actor:** `fleet_admin` or `admin` (for example the fleet management system adding a new terminal or a client's warehouse)
- **Permission:** `facilities:write`
- **Goal:** keep the list of facilities that locations can point to
- **Requirements:** FR-39
- **Preconditions:** none

**Main flow**
1. Client sends `POST /facilities` with `code`, `name`, `kind`, `latitude`, `longitude` and optionally `unlocode` and `owner_client_id`. A retry after a lost response gets `409 facility.code_taken` (no `Idempotency-Key`, Q16).
2. The system validates the input and creates the facility (version 1).
3. The system returns `201` with the facility, `Location: /api/v1/facilities/{code}` and `ETag: "1"`.

**Alternate flows**
- Edit: `PATCH /facilities/{code}` with `If-Match` changes `name`, `kind` or coordinates; history keeps the coordinates it stored.
- Deactivate / reactivate: `POST /facilities/{code}/deactivate` or `/reactivate` with `If-Match`; doing it twice changes nothing and returns `200`, whatever the `If-Match` version, so a retry after a lost answer is safe.

**Errors**

| When | Result |
|---|---|
| Validation failure | `422` |
| Code already used | `409` `facility.code_taken` |
| Name of another active facility (create, edit or reactivate) | `409` `facility.name_taken` |
| Unknown `owner_client_id` | `422` `facility.owner_not_found` |
| Unknown facility, or another client's private one | `404` `facility.not_found` |
| Stale or missing `If-Match` | `412` / `428` |

**Postconditions:** the facility can be used in new locations (or, once deactivated, can't); no history row changed.

---

## UC-11 Issue, rotate and revoke an API key

- **Actor:** Platform team (person), on the command line; not an HTTP endpoint (Q23)
- **Goal:** let a system call the API with the right role, replace its key before it expires, and cut off a leaked key
- **Requirements:** FR-23, FR-32, FR-33, NFR-14
- **Preconditions:** access to the `api` binary (container or local) and the database

**Main flow (new client)**
1. The platform team runs `api client create --name santos-port --role tracker`.
2. The platform team runs `api key create --client santos-port --ttl 90d`.
3. The system generates a 12-character `key_id` and a 32-byte random secret, stores the SHA-256 hash with `expires_at`, and prints `gf_live_<key_id>_<secret><checksum>` once.
4. Within `AUTH_REFRESH_INTERVAL`, every API replica loads the new key; the client can call the API.

**Alternate flows**
- **Rotate:** the platform team issues a second key for the same client, the client switches to it, then the platform team revokes the old one. Both keys work in between; idempotency records follow the client, so retries still match.
- **Revoke:** `api key revoke <key_id> --by <name>` sets `revoked_at` and `revoked_by`; the key gets `401` on every replica within one refresh interval.
- **Disable a client:** `api client disable --name <name> --by <name>` sets `disabled_at` and `disabled_by`; all its keys stop working at the next reload.
- **Expiry:** from 14 days before `expires_at`, responses carry `X-API-Key-Expires-At`; at `expires_at` the key gets `401` immediately (checked in memory on every request).
- **Is the old key still used?** `last_used_at` shows it before the platform team revokes.

**Errors**

| When | Result |
|---|---|
| Unknown role or client name already used | CLI exits non-zero with a message; nothing written |
| `--ttl` over 90 days | CLI exits non-zero |
| Unknown `key_id` on revoke | CLI exits non-zero |
| Database unreachable | CLI exits non-zero; running APIs keep their last key snapshot |

**Postconditions:** the key exists only as a hash; the plain key was shown once.

---

## Traceability: requirements → use cases

| Requirement | Use cases |
|---|---|
| FR-01 | UC-01 |
| FR-02, FR-03 | UC-02 (read before update); also plain `GET /vessels`, `GET /vessels/{id}` |
| FR-04 | UC-02, UC-12 |
| FR-05 | UC-01 (first position), UC-12 |
| FR-06 | UC-03 |
| FR-07, FR-08 | UC-04 |
| FR-09, FR-10 | UC-05, UC-06 (read before write); also plain `GET /cargoes`, `GET /cargoes/{id}` |
| FR-11 | UC-06 |
| FR-12, FR-13 | UC-05 |
| FR-14 | UC-02, UC-04, UC-06 |
| FR-15 | No delete endpoint for cargo (checked: `DELETE /cargoes/{id}` → `405`); UC-05, UC-13 close it |
| FR-34 | UC-13 |
| FR-35 | UC-14 |
| FR-38 | UC-04 (sets the owner); common table (404 on another client's cargo); UC-05 – UC-08, UC-13, UC-14 |
| FR-36 | UC-01, UC-03, UC-04, UC-07, UC-11, UC-12 (who is recorded on each write) |
| FR-37 | Maintenance job ([`roles.md`](roles.md)) |
| FR-16 | UC-07 |
| FR-17 | UC-08 |
| FR-18 | UC-07 (postcondition), checked in integration tests |
| FR-19 – FR-22 | UC-10 |
| FR-23 – FR-26, FR-28 | Common table + every UC |
| FR-27 | UC-01, UC-04, UC-07, UC-09 |
| FR-29, FR-30 | Platform team ([`roles.md`](roles.md)) |
| FR-32 | Common table + the "Permission" line of every UC |
| FR-33 | UC-11 |
| FR-31 | Plain `GET /facilities` (read before UC-01, UC-02, UC-07) |
| FR-39 | UC-15 |
| FR-40 | UC-04, UC-06, UC-05 |
