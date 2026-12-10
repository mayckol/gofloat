-- EXPLAIN (ANALYZE, BUFFERS) of every query the index plan of docs/entities.md names, with values taken
-- from the bench data (make bench-seed). make bench-sql prints each plan after a "#Q <query>" line: the nodes, the
-- indexes they use and the buffers they touch. Writes run inside a transaction that is rolled back.
\set ON_ERROR_STOP on
\pset format unaligned
\pset tuples_only on

-- Values: the busiest vessel, a vessel's middle page, a cargo with history, a client, a facility code.
SELECT vessel_id AS busy_vessel FROM cargoes WHERE status IN ('pending', 'in_transit')
GROUP BY vessel_id ORDER BY count(*) DESC LIMIT 1 \gset
SELECT created_at AS mid_created, id AS mid_id FROM vessels WHERE deleted_at IS NULL
ORDER BY created_at OFFSET (SELECT count(*) / 2 FROM vessels) LIMIT 1 \gset
SELECT id AS cargo, vessel_id AS cargo_vessel, created_at AS cargo_created FROM cargoes
WHERE description = 'Bench cargo' ORDER BY id OFFSET 100 LIMIT 1 \gset
SELECT published_at AS mid_published FROM outbox WHERE published_at IS NOT NULL
ORDER BY published_at OFFSET (SELECT count(*) / 2 FROM outbox WHERE published_at IS NOT NULL) LIMIT 1 \gset
SELECT max(id) AS last_outbox FROM outbox \gset
\set owner '019af0d0-0000-7000-8000-000000000003'
\set newest '''infinity'''
\set top_id '''ffffffff-ffff-ffff-ffff-ffffffffffff'''

\echo '#Q GetVessel'
EXPLAIN (ANALYZE, BUFFERS) SELECT * FROM vessels WHERE id = :'busy_vessel';

\echo '#Q ListVessels, first page'
EXPLAIN (ANALYZE, BUFFERS)
SELECT v.*, f.owner_client_id FROM vessels v LEFT JOIN facilities f ON f.code = v.facility_code
WHERE v.deleted_at IS NULL AND (v.created_at, v.id) < (:newest::timestamptz, :top_id::uuid)
ORDER BY v.created_at DESC, v.id DESC LIMIT 21;

\echo '#Q ListVessels, middle page'
EXPLAIN (ANALYZE, BUFFERS)
SELECT v.*, f.owner_client_id FROM vessels v LEFT JOIN facilities f ON f.code = v.facility_code
WHERE v.deleted_at IS NULL AND (v.created_at, v.id) < (:'mid_created'::timestamptz, :'mid_id'::uuid)
ORDER BY v.created_at DESC, v.id DESC LIMIT 21;

\echo '#Q GetLatestVesselPosition'
EXPLAIN (ANALYZE, BUFFERS)
SELECT * FROM vessel_positions WHERE vessel_id = :'busy_vessel' ORDER BY recorded_at DESC, id DESC LIMIT 1;

\echo '#Q ListTransitPositions (history, vessel half)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT p.*, f.owner_client_id, c.id AS corrected_by, COALESCE(prev.found, false), prev.facility_code, prev.owner_client_id
FROM vessel_positions p
LEFT JOIN facilities f ON f.code = p.facility_code
LEFT JOIN vessel_positions c ON c.corrects_id = p.id
LEFT JOIN LATERAL (
    SELECT true AS found, q.facility_code, qf.owner_client_id
    FROM vessel_positions q LEFT JOIN facilities qf ON qf.code = q.facility_code
    WHERE q.vessel_id = p.vessel_id AND q.recorded_at > :'cargo_created'::timestamptz
      AND (q.recorded_at, q.id) < (p.recorded_at, p.id)
      AND NOT EXISTS (SELECT 1 FROM vessel_positions qc WHERE qc.corrects_id = q.id)
    ORDER BY q.recorded_at DESC, q.id DESC LIMIT 1
) prev ON true
WHERE p.vessel_id = :'cargo_vessel' AND p.recorded_at > :'cargo_created'::timestamptz
ORDER BY p.recorded_at, p.id LIMIT 51;

\echo '#Q ListCargoes, every client (cargoes:all)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.* FROM cargoes c ORDER BY c.created_at DESC, c.id DESC LIMIT 21;

\echo '#Q ListCargoes, one owner'
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.* FROM cargoes c WHERE c.owner_client_id = :'owner' ORDER BY c.created_at DESC, c.id DESC LIMIT 21;

\echo '#Q ListCargoes, one owner and status'
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.* FROM cargoes c WHERE c.owner_client_id = :'owner' AND c.status = 'in_transit'
ORDER BY c.created_at DESC, c.id DESC LIMIT 21;

\echo '#Q ListCargoes, status'
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.* FROM cargoes c WHERE c.status = 'pending' ORDER BY c.created_at DESC, c.id DESC LIMIT 21;

\echo '#Q ListCargoes, vessel'
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.* FROM cargoes c WHERE c.vessel_id = :'busy_vessel' ORDER BY c.created_at DESC, c.id DESC LIMIT 21;

-- The query as the application sends it: one statement whose filters are parameters that may be null.
PREPARE list_cargoes(uuid, cargo_status, uuid, timestamptz, uuid, bigint) AS
SELECT c.* FROM cargoes c
WHERE ($1::uuid IS NULL OR c.owner_client_id = $1::uuid)
  AND ($2::cargo_status IS NULL OR c.status = $2::cargo_status)
  AND ($3::uuid IS NULL OR c.vessel_id = $3::uuid)
  AND ($4::timestamptz IS NULL OR (c.created_at, c.id) < ($4::timestamptz, $5::uuid))
ORDER BY c.created_at DESC, c.id DESC LIMIT $6;

\echo '#Q ListCargoes as sent, one owner and status (custom plan)'
SET plan_cache_mode = force_custom_plan;
EXPLAIN (ANALYZE, BUFFERS) EXECUTE list_cargoes(:'owner', 'in_transit', NULL, NULL, NULL, 21);

\echo '#Q ListCargoes as sent, one owner and status (generic plan)'
SET plan_cache_mode = force_generic_plan;
EXPLAIN (ANALYZE, BUFFERS) EXECUTE list_cargoes(:'owner', 'in_transit', NULL, NULL, NULL, 21);
RESET plan_cache_mode;

\echo '#Q ActiveVesselLoad (capacity check)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT (COALESCE(SUM(weight_tonnes), 0) * 1000)::bigint FROM cargoes
WHERE vessel_id = :'busy_vessel' AND status IN ('pending', 'in_transit');

\echo '#Q ListTrackingEntries, internal view'
EXPLAIN (ANALYZE, BUFFERS)
SELECT e.*, f.owner_client_id, c.id AS corrected_by FROM tracking_entries e
LEFT JOIN facilities f ON f.code = e.facility_code
LEFT JOIN tracking_entries c ON c.corrects_id = e.id
WHERE e.cargo_id = :'cargo' AND (e.recorded_at, e.id) > ('-infinity'::timestamptz, '00000000-0000-0000-0000-000000000000'::uuid)
ORDER BY e.recorded_at, e.id LIMIT 51;

\echo '#Q ListTrackingEntries, customer view'
EXPLAIN (ANALYZE, BUFFERS)
SELECT e.*, f.owner_client_id, c.id AS corrected_by FROM tracking_entries e
LEFT JOIN facilities f ON f.code = e.facility_code
LEFT JOIN tracking_entries c ON c.corrects_id = e.id
WHERE e.cargo_id = :'cargo' AND (e.recorded_at, e.id) > ('-infinity'::timestamptz, '00000000-0000-0000-0000-000000000000'::uuid)
  AND e.visibility = 'customer' AND c.id IS NULL
ORDER BY e.recorded_at, e.id LIMIT 51;

\echo '#Q GetTransitWindow'
EXPLAIN (ANALYZE, BUFFERS)
SELECT s.vessel_id, s.recorded_at, s.id, f.owner_client_id,
       (SELECT d.recorded_at FROM tracking_entries d
        WHERE d.cargo_id = s.cargo_id AND d.source = 'status_change' AND d.status_at_time = 'delivered' LIMIT 1)
FROM tracking_entries s LEFT JOIN facilities f ON f.code = s.facility_code
WHERE s.cargo_id = :'cargo' AND s.source = 'status_change' AND s.status_at_time = 'in_transit';

\echo '#Q ListFacilities, a client'
EXPLAIN (ANALYZE, BUFFERS)
SELECT * FROM facilities WHERE code > '' AND deactivated_at IS NULL
  AND (owner_client_id IS NULL OR owner_client_id = :'owner') ORDER BY code LIMIT 51;

\echo '#Q ListUnpublishedOutbox (relay)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, event_id, aggregate_id, type, payload, trace_context FROM outbox
WHERE published_at IS NULL ORDER BY id LIMIT 100;

\echo '#Q OutboxLag (metrics, every scrape)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT (SELECT count(*) FROM outbox WHERE published_at IS NULL),
       (SELECT min(created_at) FROM outbox WHERE published_at IS NULL);

\echo '#Q OldestUnauditedOutbox (metrics, once a minute)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT (SELECT o.published_at FROM outbox o WHERE o.published_at IS NOT NULL
          AND NOT EXISTS (SELECT 1 FROM cargo_events e WHERE e.event_id = o.event_id)
        ORDER BY o.published_at LIMIT 1);

\echo '#Q ListUnauditedOutbox (backfill)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT o.id FROM outbox o WHERE o.published_at IS NOT NULL AND o.id > 0 AND o.id <= :last_outbox
  AND NOT EXISTS (SELECT 1 FROM cargo_events e WHERE e.event_id = o.event_id) ORDER BY o.id LIMIT 100;

BEGIN;
\echo '#Q DeleteAuditedOutbox (cleanup batch)'
EXPLAIN (ANALYZE, BUFFERS)
DELETE FROM outbox WHERE id IN (
    SELECT o.id FROM outbox o
    WHERE o.published_at IS NOT NULL AND o.published_at < :'mid_published'::timestamptz
      AND EXISTS (SELECT 1 FROM cargo_events e WHERE e.event_id = o.event_id)
    ORDER BY o.published_at LIMIT 500);

\echo '#Q DeleteExpiredIdempotencyKeys (cleanup)'
EXPLAIN (ANALYZE, BUFFERS) DELETE FROM idempotency_keys WHERE expires_at <= now();
ROLLBACK;

\echo '#Q GetIdempotencyKey (replay)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT request_hash, response_status, response_headers, response_body FROM idempotency_keys
WHERE client_id = :'owner' AND method = 'POST' AND path = '/api/v1/cargoes' AND key = 'bench-42';
