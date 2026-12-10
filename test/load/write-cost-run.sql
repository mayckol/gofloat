-- One run of write-cost.sql for the index in :variant ('(all indexes)' drops none). The checkpoint first
-- makes every run pay the same full-page writes, so the WAL of two runs compares.
CHECKPOINT;
BEGIN;
SELECT set_config('bench.variant', :'variant', true) \g /dev/null
DO $$
DECLARE
  v text := current_setting('bench.variant');
  t timestamptz;
  w pg_lsn;
  cargo_ms int; tracking_ms int; position_ms int; status_ms int;
  cargo_kb int; tracking_kb int; position_kb int; status_kb int;
BEGIN
  IF v <> '(all indexes)' THEN
    EXECUTE format('DROP INDEX %I', v);
  END IF;

  t := clock_timestamp();
  w := pg_current_wal_insert_lsn();
  INSERT INTO cargoes (id, description, weight_tonnes, status, vessel_id, origin_latitude, origin_longitude,
                       origin_facility_code, destination_latitude, destination_longitude, destination_facility_code,
                       owner_client_id, version, created_at, created_by, updated_at, updated_by)
  SELECT uuidv7(), description, weight_tonnes, status, vessel_id, origin_latitude, origin_longitude,
         origin_facility_code, destination_latitude, destination_longitude, destination_facility_code,
         owner_client_id, 1, now(), created_by, now(), updated_by
  FROM cargoes LIMIT 20000;
  cargo_ms := extract(epoch FROM clock_timestamp() - t) * 1000;
  cargo_kb := pg_wal_lsn_diff(pg_current_wal_insert_lsn(), w) / 1024;

  t := clock_timestamp();
  w := pg_current_wal_insert_lsn();
  INSERT INTO tracking_entries (id, cargo_id, vessel_id, latitude, longitude, facility_code, status_at_time, source,
                                visibility, recorded_at, created_by)
  SELECT uuidv7(), cargo_id, vessel_id, latitude, longitude, facility_code, status_at_time, source, visibility, now(),
         created_by
  FROM tracking_entries LIMIT 50000;
  tracking_ms := extract(epoch FROM clock_timestamp() - t) * 1000;
  tracking_kb := pg_wal_lsn_diff(pg_current_wal_insert_lsn(), w) / 1024;

  t := clock_timestamp();
  w := pg_current_wal_insert_lsn();
  INSERT INTO vessel_positions (id, vessel_id, latitude, longitude, recorded_at, created_by)
  SELECT uuidv7(), vessel_id, latitude, longitude, now(), created_by FROM vessel_positions LIMIT 20000;
  position_ms := extract(epoch FROM clock_timestamp() - t) * 1000;
  position_kb := pg_wal_lsn_diff(pg_current_wal_insert_lsn(), w) / 1024;

  t := clock_timestamp();
  w := pg_current_wal_insert_lsn();
  UPDATE cargoes SET status = 'delivered', version = version + 1, updated_at = now()
  WHERE id IN (SELECT id FROM cargoes WHERE status = 'in_transit' LIMIT 20000);
  status_ms := extract(epoch FROM clock_timestamp() - t) * 1000;
  status_kb := pg_wal_lsn_diff(pg_current_wal_insert_lsn(), w) / 1024;

  RAISE NOTICE '% | WAL kB: cargo inserts % | tracking inserts % | position inserts % | status changes % | ms: % | % | % | %',
    v, cargo_kb, tracking_kb, position_kb, status_kb, cargo_ms, tracking_ms, position_ms, status_ms;
END $$;
ROLLBACK;
VACUUM cargoes, tracking_entries, vessel_positions;
