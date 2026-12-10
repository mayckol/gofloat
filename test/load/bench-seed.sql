-- The benchmark dataset of docs/entities.md, "Benchmark analysis": run by `make bench-seed` on the bench
-- stack (make bench-up), never on a database you care about. scale = 1 gives the planned volumes:
--   5,000 vessels, 1,000,000 cargoes, 10,000,000 tracking entries, 5,000,000 vessel positions,
--   500,000 idempotency keys (half expired), 1,000,000 published + 10,000 unpublished outbox rows.
-- A fixed random seed makes the values repeatable; ids are UUIDv7 made at insert time. The tracking and
-- position tables refuse DELETE and TRUNCATE, so run it once per fresh stack (make bench-down removes it).
-- It runs in one transaction: a failure leaves nothing behind.
\set ON_ERROR_STOP on
\if :{?scale}
\else
  \set scale 1
\endif

CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

BEGIN;

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM vessels WHERE name LIKE 'Bench %') THEN
    RAISE EXCEPTION 'the bench data is already loaded: make bench-down && make bench-up for a fresh stack';
  END IF;
END $$;

SELECT setseed(0.42);

CREATE TEMP TABLE bench_ports AS
SELECT row_number() OVER (ORDER BY code) - 1 AS n, code, latitude, longitude
FROM facilities WHERE owner_client_id IS NULL;

-- Vessels: all in service, at a seaport, with room for any burst.
CREATE TEMP TABLE bench_vessels AS
SELECT i, uuidv7() AS id, p.code, p.latitude, p.longitude, now() - random() * interval '365 days' AS created_at
FROM generate_series(1, greatest(50, round(5000 * :scale))::int) AS i
JOIN bench_ports p ON p.n = i % (SELECT count(*) FROM bench_ports);

INSERT INTO vessels (id, name, capacity_tonnes, latitude, longitude, facility_code, created_at, created_by, updated_at, updated_by)
SELECT id, 'Bench ' || lpad(i::text, 6, '0'), 1000000, latitude, longitude, code,
       created_at, '019af0d0-0000-7000-8000-000000000004', created_at, '019af0d0-0000-7000-8000-000000000004'
FROM bench_vessels;

-- Cargoes: mixed statuses and owners. The first 10 vessels are busy: each carries 5,000 × scale active cargoes.
CREATE TEMP TABLE bench_cargoes AS
WITH busy AS (
  SELECT v.id AS vessel_id, CASE WHEN random() < 0.5 THEN 'pending' ELSE 'in_transit' END::cargo_status AS status
  FROM bench_vessels v, generate_series(1, round(5000 * :scale)::int)
  WHERE v.i <= 10
), spread AS (
  SELECT v.id AS vessel_id,
         CASE WHEN r < 0.2 THEN 'pending' WHEN r < 0.4 THEN 'in_transit' WHEN r < 0.95 THEN 'delivered' ELSE 'cancelled' END::cargo_status AS status
  FROM (SELECT 1 + floor(random() * (SELECT count(*) FROM bench_vessels))::int AS vn, random() AS r
        FROM generate_series(1, round(1000000 * :scale)::int - 10 * round(5000 * :scale)::int)) s
  JOIN bench_vessels v ON v.i = s.vn
)
SELECT row_number() OVER () AS n, uuidv7() AS id, vessel_id, status,
       CASE WHEN o < 0.6 THEN '019af0d0-0000-7000-8000-000000000003'
            WHEN o < 0.9 THEN '019af0d0-0000-7000-8000-000000000001'
            ELSE '019af0d0-0000-7000-8000-000000000005' END::uuid AS owner,
       now() - random() * interval '365 days' AS created_at,
       floor(random() * (SELECT count(*) FROM bench_ports))::int AS origin,
       floor(random() * (SELECT count(*) FROM bench_ports))::int AS destination
FROM (SELECT vessel_id, status, random() AS o FROM busy UNION ALL SELECT vessel_id, status, random() FROM spread) c;

INSERT INTO cargoes (id, description, weight_tonnes, status, vessel_id,
                     origin_latitude, origin_longitude, origin_facility_code,
                     destination_latitude, destination_longitude, destination_facility_code,
                     owner_client_id, version, created_at, created_by, updated_at, updated_by)
SELECT c.id, 'Bench cargo', round((0.1 + random() * 50)::numeric, 3), c.status, c.vessel_id,
       o.latitude, o.longitude, o.code, d.latitude, d.longitude, d.code,
       c.owner, 1, c.created_at, c.owner, c.created_at, c.owner
FROM bench_cargoes c
JOIN bench_ports o ON o.n = c.origin
JOIN bench_ports d ON d.n = c.destination;

-- Tracking: ten entries per cargo, the first one 'created', the rest reported positions.
INSERT INTO tracking_entries (id, cargo_id, vessel_id, latitude, longitude, facility_code, status_at_time,
                              source, visibility, recorded_at, created_by)
SELECT uuidv7(), c.id, c.vessel_id, p.latitude, p.longitude, p.code, c.status,
       CASE WHEN k = 1 THEN 'created' ELSE 'manual' END::tracking_source,
       CASE WHEN k = 1 OR random() < 0.5 THEN 'customer' ELSE 'internal' END::tracking_visibility,
       c.created_at + k * interval '6 hours', '019af0d0-0000-7000-8000-000000000002'
FROM bench_cargoes c
CROSS JOIN generate_series(1, 10) AS k
JOIN bench_ports p ON p.n = (c.origin + k) % (SELECT count(*) FROM bench_ports);

-- Vessel positions: about a thousand per vessel at scale 1, at sea.
INSERT INTO vessel_positions (id, vessel_id, latitude, longitude, recorded_at, created_by)
SELECT uuidv7(), v.id, round((random() * 120 - 60)::numeric, 6), round((random() * 340 - 170)::numeric, 6),
       v.created_at + g * interval '1 hour', '019af0d0-0000-7000-8000-000000000002'
FROM bench_vessels v
CROSS JOIN generate_series(1, round(5000000 * :scale / (SELECT count(*) FROM bench_vessels))::int) AS g;

-- Idempotency keys: half expired, as the cleanup job would find them.
INSERT INTO idempotency_keys (client_id, method, path, key, request_hash, response_status, response_headers,
                              response_body, created_at, expires_at)
SELECT '019af0d0-0000-7000-8000-000000000003', 'POST', '/api/v1/cargoes', 'bench-' || g,
       sha256(convert_to(g::text, 'UTF8')), 201, '{}', '{}',
       now() - interval '1 day' * (g % 2) - interval '1 hour',
       now() - interval '1 day' * (g % 2) + interval '23 hours'
FROM generate_series(1, round(500000 * :scale)::int) AS g;

-- Outbox: published rows already in the audit, plus a backlog the relay has not sent yet.
CREATE TEMP TABLE bench_events AS
SELECT e.g, uuidv7() AS event_id, c.id AS cargo_id, now() - random() * interval '30 days' AS occurred_at
FROM (SELECT g, 1 + floor(random() * (SELECT count(*) FROM bench_cargoes))::int AS cn
      FROM generate_series(1, round(1010000 * :scale)::int) AS g) e
JOIN bench_cargoes c ON c.n = e.cn;

INSERT INTO outbox (event_id, aggregate_id, type, payload, created_at, published_at)
SELECT event_id, cargo_id, 'cargo.status_changed',
       jsonb_build_object('event_id', event_id, 'cargo_id', cargo_id, 'old_status', 'pending',
                          'new_status', 'in_transit', 'occurred_at', occurred_at),
       occurred_at, CASE WHEN g <= round(1000000 * :scale) THEN occurred_at + interval '1 second' END
FROM bench_events ORDER BY occurred_at;

INSERT INTO cargo_events (event_id, cargo_id, old_status, new_status, occurred_at, received_at)
SELECT event_id, cargo_id, 'pending', 'in_transit', occurred_at, occurred_at + interval '2 seconds'
FROM bench_events WHERE g <= round(1000000 * :scale);

COMMIT;

VACUUM ANALYZE;

SELECT relname AS "table", n_live_tup AS rows
FROM pg_stat_user_tables
WHERE relname IN ('vessels', 'cargoes', 'tracking_entries', 'vessel_positions', 'idempotency_keys', 'outbox', 'cargo_events')
ORDER BY relname;
