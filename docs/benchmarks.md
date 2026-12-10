# Benchmarks

Wave 3.2: load, failover, overload and index checks, following
[`entities.md` → "Benchmark analysis"](entities.md#benchmark-analysis-after-implementation). Measured on
2026-12-10 on one developer machine (every container on the same host), so the absolute times only show
the order of magnitude. The shape is what matters: which index serves each query and how its cost grows.

## How to run it again

```bash
POSTGRES_PORT=5452 make bench-up            # compose project gofloat-bench, obs profile, pg_stat_statements
make bench-seed BENCH_SCALE=0.1             # 10% of the planned volume; BENCH_SCALE=1 is the full plan
make bench-sql                              # EXPLAIN (ANALYZE, BUFFERS) of every indexed query (test/load/explain.sql)
make load SCENARIO=reads                    # or ratelimit, bookings (MODE=spread|hot), failover, overload
make bench-sql SQL=test/load/write-cost.sql # write cost of each optional index
make bench-down                             # removes the stack and its volumes
```

The overload scenario needs replicas that hold one request at a time:
`HTTP_MAX_IN_FLIGHT=1 POSTGRES_PORT=5452 make bench-up`. The failover scenario needs a replica stopped
during the run (see the comment in `test/load/failover.js`). k6 runs from the `grafana/k6:2.4.0` image with
the demo keys of `.env.example`.

## Data volume

The plan's volumes were scaled down for the disk at hand. Plans were captured at 1% and 10%; the load runs
used 10%.

| Table | Planned (BENCH_SCALE=1) | Measured at 10% |
|---|---|---|
| vessels | 5,000 | 503 |
| facilities | 20 + added | 21 |
| cargoes | 1,000,000 (10 vessels with 5,000 active cargoes each, at full scale) | 103,461 |
| tracking_entries | 10,000,000 | 1,003,461 |
| vessel_positions | 5,000,000 | 500,003 |
| idempotency_keys | 500,000 (half expired) | 25,000 |
| outbox | 1,010,000 (10,000 unpublished) | 24,312 after the cleanup job ran |
| cargo_events | matches the published outbox | 101,000 |

The seed (`test/load/bench-seed.sql`) uses a fixed random seed, runs in one transaction and refuses to run
on a database that already holds bench data.

## API latency (k6, 10% data)

### Reads

`make load SCENARIO=reads`: every read endpoint, mixed, at 90 requests/s for 60 s from all five demo keys,
so it stays under the per-key and per-IP limits. 5,400 requests, all `200`.

| Endpoint | p50 | p95 | p99 |
|---|---|---|---|
| `GET /vessels` | 1.70 ms | 2.62 ms | 3.18 ms |
| `GET /vessels/{id}` | 1.45 ms | 2.37 ms | 2.78 ms |
| `GET /cargoes` | 1.84 ms | 2.84 ms | 3.30 ms |
| `GET /cargoes?status=` | 1.92 ms | 2.96 ms | 3.40 ms |
| `GET /cargoes?vessel_id=` | 1.89 ms | 2.89 ms | 3.36 ms |
| `GET /cargoes/{id}` | 1.38 ms | 2.27 ms | 2.69 ms |
| `GET /cargoes/{id}/tracking` | 2.01 ms | 3.10 ms | 3.53 ms |
| `GET /facilities` | 1.49 ms | 2.34 ms | 2.83 ms |

### Rate limit (nginx)

`make load SCENARIO=ratelimit`: one viewer key at 100 requests/s for 10 s, against the per-key limit of
20 r/s with a burst of 40.

| Answer | Count |
|---|---|
| `200` | 240 (burst 40 + 20/s × 10 s) |
| `429` with `Retry-After: 1` | 761 |

p95 1.99 ms; a `429` never reaches a replica.

### Load shedding (overload)

`make load SCENARIO=overload` on replicas started with `HTTP_MAX_IN_FLIGHT=1`: 50 users read
`/cargoes?limit=100` back to back for 10 s with five keys. nginx answered most requests `429` (per-key and
per-IP limits); of those it passed on, each replica shed what arrived while it was busy.

| Replica | `200` | `503 server.overloaded` |
|---|---|---|
| api-1 | 1,400 | 98 |
| api-2 | 1,405 | 98 |

Every `503` carried `Retry-After: 1` and the code `server.overloaded`. Both replicas served and shed in equal
parts, so nginx kept both in rotation: it does not retry a `503` and does not mark a replica down for one.

### Failover

`make load SCENARIO=failover`: 50 reads/s for 40 s; `api-1` stopped 10 s in (it took 3 s to stop).

| Result | Count |
|---|---|
| Requests | 2,001, all answered `200` to the client |
| Retried by nginx on the other replica | 5 (4 after a `504` timeout, 1 after a `502`) |
| Slowest request | 1 s (`proxy_connect_timeout` to the stopped replica, then the retry) |

No client saw a `5xx`. The five retries were the requests in flight on `api-1` while it stopped; nginx
re-sent them to `api-2` (they were `GET`s, which `proxy_next_upstream error timeout` retries).

### Bookings: spread across vessels against one busy vessel

`make load SCENARIO=bookings MODE=spread` and `MODE=hot`: the same offered rate, 35 bookings/s for 20 s
(700 bookings) with the operator and admin keys, either across 100 vessels or all on one vessel. Each
booking locks its vessel row (`FOR UPDATE`) to check capacity. A sampler read `pg_locks` every 100 ms
during each run.

| Run | Bookings | `201` | Write p95 | Write max | Lock waits seen (250 samples) | Time to drain |
|---|---|---|---|---|---|---|
| spread (100 vessels) | 700 | 700 | 6.48 ms | 20.95 ms | 0 | none: every booking finished within its second |
| hot (1 vessel) | 701 | 701 | 6.63 ms | 10.41 ms | 0 | none |

At this rate one vessel is no slower than a hundred: a booking holds its vessel lock for well under a
millisecond, so bookings on one vessel line up without a measurable wait. Against the
[ingestion review criteria](decisions.md#when-to-revisit-asynchronous-ingestion) (about 40 writes/s at peak),
nothing here calls for buffering bookings. No write latency target has been agreed yet; the measured p95 of
about 7 ms is the number to compare with one.

The capacity check sums the active cargo of the vessel from the index, so its cost grows with that cargo.
After three more hot runs the busy vessel held 2,627 active cargoes and a fresh hot run measured p95
11.47 ms (max 19.25 ms), still 701 of 701 `201`. Before that, right after the write-cost runs (which roll
back 140,000 cargo inserts, many on the busy vessels) and before a vacuum, the same run reached p95 3.65 s
and replicas shed a third of the bookings with `503`: the index-only scan had to visit the heap for every dead
entry. Autovacuum clears that in normal operation; a mass rollback on one vessel is not a pattern the API
produces.

An earlier run counted 21 bookings out of 700 as failed: k6 spread requests over the keys by each user's own
iteration number, so one key briefly went over its 20 r/s limit and got `429`. The scenarios now take the
test-wide iteration number (`exec.scenario.iterationInTest`).

## Query plans

`make bench-sql` captures `EXPLAIN (ANALYZE, BUFFERS)` for every query of the index plan. Buffers at 1%
and 10%:

| Query | Index used (10%) | Buffers 1% | Buffers 10% |
|---|---|---|---|
| GetVessel | `vessels_pkey` | 1 (seq scan, 53 rows) | 3 |
| ListVessels, first and middle page | `vessels_created_at_id_idx` (backward, no sort) | 8 (seq scan + sort, 53 rows) | 32 |
| GetLatestVesselPosition | `vessel_positions_vessel_id_recorded_at_id_idx` | 4 | 4 |
| ListCargoes, every client | `cargoes_created_at_id_idx` | 23 | 24 |
| ListCargoes, one owner | `cargoes_owner_client_id_created_at_id_idx` | 23 | 24 |
| ListCargoes, one owner and status | `cargoes_owner_client_id_status_created_at_id_idx` | 23 | 24 |
| ListCargoes, status | `cargoes_status_created_at_id_idx` | 23 | 24 |
| ListCargoes, vessel | `cargoes_vessel_id_created_at_id_idx` | 22 | 24 |
| ActiveVesselLoad (capacity check) | `cargoes_active_vessel_weight_idx`, Index Only Scan | 3 | 5 |
| ListTrackingEntries, customer view | `tracking_entries_cargo_id_recorded_at_id_idx` | 37 | 34 |
| ListTrackingEntries, internal view | same, plus a small sort | 34 | 40 |
| ListUnpublishedOutbox (relay) | `outbox_unpublished_idx` | 1 | 1 |
| GetIdempotencyKey (replay) | `idempotency_keys_pkey` | 3 | 4 |
| DeleteExpiredIdempotencyKeys | `idempotency_keys_expires_at_idx` | 2 | 26,839 (deletes 12,500 expired rows) |
| DeleteAuditedOutbox (one batch of 500) | `outbox_published_at_idx` + `cargo_events_event_id_key` | 1,974 (seq scan) | 3,546 |
| OutboxLag (metrics, every scrape) | seq scans of `outbox` and `cargo_events` | 532 | 5,295 (58 ms) |
| ListUnauditedOutbox (backfill) | seq scans of `outbox` and `cargo_events` | 530 | 5,293 (56 ms) |

What this shows:
1. **Every paginated list uses its index in key order, with no sort**, and reads about 24 buffers whatever
   the table size. At 1% the tiny `vessels` table is read whole, which is cheaper there; at 10% the index
   takes over.
2. **The capacity check is an Index Only Scan**, as planned.
3. **The internal history view sorts its page** (a merge of the cargo's entries and its vessel's positions),
   on at most one page of rows. Its buffers stayed flat (34 → 40).
4. **`ListFacilities` reads the whole table and sorts it**: 21 rows in one buffer. That stays right until
   there are hundreds of facilities.
5. **Two queries grow with the tables**: `OutboxLag` (behind the lag metrics) and `ListUnauditedOutbox`
   (the backfill command) compare the whole outbox with the whole audit table. See the findings below
   (measured before Q38 split `OutboxLag`).

### The generic-plan risk of `ListCargoes`

`ListCargoes` is one statement with optional filters (`(param IS NULL OR column = param)`). With the
filters' actual values (a custom plan) Postgres picks the right composite index. If it switched to a generic
plan, the plan would fall back to `cargoes_created_at_id_idx` and filter: 164 buffers instead of 24 at 10%.
In a psql session the prepared statement stayed on custom plans after repeated executions
(`pg_prepared_statements.generic_plans = 0`). Under load, `pg_stat_statements` showed 4,060 calls at
46 buffers and 0.19 ms per call on average (pages of 20 rows with their facility joins), well under the
164 buffers the generic plan reads. This Postgres version does not count generic plans per statement, so
that average is the evidence. Nothing to change now; if it ever switches, the fix is
`plan_cache_mode = force_custom_plan` for the API's role.

### Integration test (NFR-13)

`internal/infra/database/repository/indexes_integration_test.go` explains the statement each repository
call sends, with its own arguments, and with sequential scans, bitmap scans and sorts priced out. It fails
when a plan still needs a sequential scan or a sort, or does not use the index the table above names, at
any table size. Dropping `cargoes_owner_client_id_created_at_id_idx` makes it fail ("one client's cargo"
falls back to `cargoes_created_at_id_idx`).

## Top queries under load (`pg_stat_statements`)

Statistics reset before the read run; the window covers the read run, one booking run and one cleanup
round of the worker.

| Query | Calls | Total | Mean | Rows |
|---|---|---|---|---|
| `OutboxLag` (lag metrics, every scrape) | 32 | 1,112 ms | 34.8 ms | 32 |
| `InsertCargo` | 701 | 277 ms | 0.40 ms | 701 |
| `ListCargoes` | 2,030 | 240 ms | 0.12 ms | 42,463 |
| `InsertTrackingEntry` | 701 | 196 ms | 0.28 ms | 701 |
| `ListVessels` | 678 | 141 ms | 0.21 ms | 14,398 |
| `GetCargo` | 1,350 | 116 ms | 0.09 ms | 1,350 |
| `GetVessel` | 675 | 89 ms | 0.13 ms | 675 |
| FK check `vessels FOR KEY SHARE` | 4,907 | 70 ms | 0.01 ms | 4,907 |
| `ActiveVesselLoad` | 701 | 62 ms | 0.09 ms | 701 |

The metrics query alone took more database time than all the bookings together.

## Index usefulness and write cost

### Index scans (`pg_stat_user_indexes`) and sizes, 10% data

Indexes with no scans in the window are all constraints (they enforce uniqueness or back a foreign key, and
are probed on writes, not counted as scans) or serve paths the load did not take.

| Table | Index | Scans | Size | Table size |
|---|---|---|---|---|
| cargoes | `cargoes_pkey` | 2,051 | 3.2 MB | 20 MB |
| cargoes | `cargoes_created_at_id_idx` | 408 | 5.2 MB | |
| cargoes | `cargoes_owner_client_id_created_at_id_idx` | 272 | 7.7 MB | |
| cargoes | `cargoes_owner_client_id_status_created_at_id_idx` | 270 | 9.1 MB | |
| cargoes | `cargoes_status_created_at_id_idx` | 405 | 6.5 MB | |
| cargoes | `cargoes_vessel_id_created_at_id_idx` | 675 | 7.8 MB | |
| cargoes | `cargoes_active_vessel_weight_idx` | 701 | 2.4 MB | |
| tracking_entries | `tracking_entries_cargo_id_recorded_at_id_idx` | 1,350 | 74 MB | 135 MB |
| tracking_entries | `tracking_entries_corrects_id_key` | 1,890 | 8 kB | |
| tracking_entries | `tracking_entries_id_cargo_id_key` | 0 | 47 MB | |
| tracking_entries | `tracking_entries_pkey` | 0 | 30 MB | |
| vessel_positions | `vessel_positions_vessel_id_recorded_at_id_idx` | 0 | 48 MB | 56 MB |
| vessel_positions | `vessel_positions_corrects_id_key` | 0 | 8 kB | |
| vessel_positions | `vessel_positions_id_vessel_id_key` | 0 | 24 MB | |
| vessel_positions | `vessel_positions_pkey` | 0 | 15 MB | |
| vessels | `vessels_pkey` | 2,778 | 32 kB | 80 kB |
| vessels | `vessels_created_at_id_idx` | 678 | 48 kB | |
| vessels | `vessels_active_name_key` | 0 | 40 kB | |
| facilities | `facilities_owner_client_id_code_idx` | 8,830 | 16 kB | 8 kB |
| facilities | `facilities_pkey`, `facilities_active_name_key` | 0 | 16 kB each | |
| outbox | `outbox_unpublished_idx` | 386 | 40 kB | 33 MB |
| outbox | `outbox_pkey` / `outbox_event_id_key` / `outbox_published_at_idx` | 11 / 4 / 2 | 2.2 / 4.5 / 2.2 MB | |
| cargo_events | `cargo_events_event_id_key` | 11 | 3.1 MB | 8.3 MB |
| idempotency_keys | `idempotency_keys_expires_at_idx` / `idempotency_keys_pkey` | 2 / 0 | 0.3 / 6.5 MB | 7.3 MB |
| api_clients, api_keys | every index | 0–2 | 16 kB each | 8 kB |

`facilities_owner_client_id_code_idx` serves the facility joins of the vessel and history reads as an Index
Only Scan on `code` (it holds `owner_client_id`, which the visibility rule needs), so the planner prefers it
to the primary key. The vessel position indexes show 0 scans because the read mix had no cargo in transit
on a vessel with positions in the window; the plans above show them serving the latest position and the
vessel half of the history.

### Write cost of the optional indexes

`make bench-sql SQL=test/load/write-cost.sql`: for each optional index, drop it inside a transaction, write
20,000 cargoes, 50,000 tracking entries, 20,000 vessel positions and 20,000 status changes, record the WAL
each batch wrote, roll back. A checkpoint before each run makes every run pay the same full-page writes.
WAL bytes are the steady measure; times on this shared machine varied by 2× between identical runs.

| Index dropped | WAL of 20,000 cargo inserts | Saved |
|---|---|---|
| none | 22,356 kB | |
| `cargoes_active_vessel_weight_idx` | 19,971 kB | 2,385 kB (11%) |
| `cargoes_owner_client_id_created_at_id_idx` | 19,529 kB | 2,827 kB (13%) |
| `cargoes_owner_client_id_status_created_at_id_idx` | 19,114 kB | 3,242 kB (15%) |
| `tracking_entries_corrects_id_key` | 22,356 kB (tracking inserts unchanged) | 0 |
| `vessel_positions_corrects_id_key` | 22,370 kB (position inserts 9,124 kB either way) | 0 |

The two `corrects_id` indexes are partial (`WHERE corrects_id IS NOT NULL`), so an ordinary entry or
position never touches them; they cost a write only for a correction. The WAL of the tracking inserts and the
status changes moved by ±25% between two identical runs (full-page writes on the large tables), more than
any one index changes it, so those columns are left out.

## Decisions: every index of the plan

| Table | Index | Decision | Evidence |
|---|---|---|---|
| vessels | PK `id` | keep | 2,778 scans; `GetVessel` |
| vessels | UNIQUE `lower(name) WHERE deleted_at IS NULL` | keep | enforces A11; probed on every create |
| vessels | `(created_at, id) WHERE deleted_at IS NULL` | keep | `ListVessels` reads 32 buffers, no sort |
| vessel_positions | `(vessel_id, recorded_at, id)` | keep | latest position: 4 buffers; history vessel half |
| vessel_positions | UNIQUE `(corrects_id) WHERE corrects_id IS NOT NULL` | keep | one correction per position; 8 kB; 0 cost on ordinary inserts |
| facilities | PK `code`, UNIQUE active name, `(owner_client_id, code)` | keep | 8,830 scans of `(owner_client_id, code)` in joins; the other two are constraints on a 21-row table |
| cargoes | PK `id` | keep | 2,051 scans |
| cargoes | `(created_at, id)` | keep | `cargoes:all` lists, 24 buffers |
| cargoes | `(owner_client_id, created_at, id)` | keep | 272 scans; customer lists, 24 buffers; 13% of cargo-insert WAL |
| cargoes | `(owner_client_id, status, created_at, id)` | keep | 270 scans; customer status lists, 24 buffers; 15% of cargo-insert WAL |
| cargoes | `(status, created_at, id)` | keep | 405 scans |
| cargoes | `(vessel_id, created_at, id)` | keep | 675 scans |
| cargoes | `(vessel_id) INCLUDE (weight_tonnes) WHERE active` | keep | every booking's capacity check, Index Only Scan, 3–5 buffers; 11% of cargo-insert WAL |
| tracking_entries | `(cargo_id, recorded_at, id)` | keep | 1,350 scans; history pages flat at 34–40 buffers |
| tracking_entries | UNIQUE `(corrects_id) WHERE corrects_id IS NOT NULL` | keep | 1,890 scans (marking `corrected_by` on reads); 8 kB |
| outbox | PK `id` | keep | publish order; the cleanup's delete by id |
| outbox | `(id) WHERE published_at IS NULL` | keep | relay batch: 1 buffer; 40 kB |
| outbox | `(published_at) WHERE published_at IS NOT NULL` | keep | cleanup batch uses it at 10% (it seq-scanned at 1%) |
| idempotency_keys | UNIQUE `(client_id, method, path, key)` | keep | claim and replay: 4 buffers |
| idempotency_keys | `(expires_at)` | keep | cleanup of expired keys |
| cargo_events | UNIQUE `event_id` | keep | duplicate check of the consumer and the cleanup |
| api_clients | PK `id`, UNIQUE `name` | keep | constraints; tiny table |
| api_keys | PK `key_id`, `(client_id) WHERE revoked_at IS NULL` | keep | constraint; a client's live keys (CLI); tiny table |

Not in the plan but present: `tracking_entries (id, cargo_id)` (47 MB) and `vessel_positions (id, vessel_id)`
(24 MB) back the composite foreign keys that keep a correction on the same cargo or vessel as what it
corrects. They are never scanned by a read; they are the price of that rule in the database, a third of the
size of their tables. Kept: dropping them means checking the rule only in the service.

No index is removed and none is changed.

## Findings

1. **The lag metrics scan the outbox and the audit table on every scrape.** `OutboxLag` takes 35–58 ms at
   10% (5,295 buffers) and grows with the tables: about 0.6 s per scrape at full scale, every 5 s. The part
   that grows is the "oldest published event missing from the audit" age (an anti-join of the two tables).
   The backfill command's `ListUnauditedOutbox` has the same shape but runs only by hand. Addressed by
   Q38: that part is now its own query, `OldestUnauditedOutbox`, which the worker runs at most once a
   minute; `OutboxLag` keeps only the unpublished count and age, on `outbox_unpublished_idx`, at every
   scrape. The measurements above are of the query before the split.
2. **Bookings do not contend at the planned peak.** One busy vessel answers as fast as a hundred at 35
   bookings/s; no lock wait was seen. The capacity check grows with the active cargo on the vessel
   (p95 6.6 ms at about 700, 11.5 ms at 2,627); the plan's 5,000 active cargoes on one vessel should be
   measured at full scale.
3. **Failover and load shedding behave as designed.** No client saw a `5xx` when a replica stopped; a full
   replica sheds with `503` and `Retry-After: 1`, and nginx keeps both replicas in rotation.
4. **The generic-plan risk of `ListCargoes` did not appear** under load.

## Dashboards

Taken on the dev stack with the obs profile (`POSTGRES_PORT=5452 make docker-run-obs`) during a read run,
a booking run and a rate-limit burst. Grafana is on `127.0.0.1:3000`, Prometheus on `127.0.0.1:9090`,
Jaeger on `127.0.0.1:16686`.

**API overview:** requests, request rate and p50/p95/p99 latency per route. The error-rate panel is empty
because no request ended in a `5xx`.

![API overview](assets/benchmarks/grafana-api-overview.jpg)

**Rejections by reason** (lower part of the same dashboard): the API's own rejections (`server.overloaded`,
`request.timeout`). The `429`s of nginx do not reach the API, so they are not counted here.

![Rejections](assets/benchmarks/grafana-api-overview-rejections.jpg)

**Events:** outbox lag, oldest unpublished event and consumer lag, all at 0.

![Events](assets/benchmarks/grafana-events.jpg)

**Oldest published event missing from the audit.** The panel read 1.6 hours: a local `make migrate-down`
had rolled back the migration that creates `cargo_events`, so an event that Kafka had delivered and the
consumer had committed was no longer in the audit. `worker backfill-audit 1` added it back and the panel
fell to 0. Left alone, `AuditBehind` would have fired at 24 hours.

![Audit backfill](assets/benchmarks/grafana-events-audit-backfill.jpg)

**Prometheus:** both replicas and the worker scraped; both alerts inactive.

![Prometheus targets](assets/benchmarks/prometheus-targets.jpg)
![Prometheus alerts](assets/benchmarks/prometheus-alerts.jpg)

**Jaeger:** a trace per request, with its database spans.

![Jaeger traces](assets/benchmarks/jaeger-traces.jpg)

## Not done

1. **Full scale.** Runs used 10% of the planned volume; the disk had about 25 GB free. Run
   `make bench-seed BENCH_SCALE=1` on a larger disk to confirm the flat buffers at ×10 again.
