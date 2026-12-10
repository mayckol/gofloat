-- Step 5 of the benchmark analysis (docs/entities.md): what each optional index costs on writes. Each run
-- drops one index (or none) inside a transaction, then writes 20,000 cargoes, 50,000 tracking entries,
-- 20,000 vessel positions and 20,000 status changes (in_transit -> delivered), and prints the WAL each batch
-- wrote and its time. WAL bytes are the steady measure of write work; times vary with the machine. Each
-- run is rolled back and the tables vacuumed, so the data and the indexes stay as they were.
-- Run on the bench stack: make bench-sql SQL=test/load/write-cost.sql
\set ON_ERROR_STOP on
\set QUIET on
\set variant '(all indexes)'
\ir write-cost-run.sql
\set variant 'cargoes_active_vessel_weight_idx'
\ir write-cost-run.sql
\set variant 'cargoes_owner_client_id_created_at_id_idx'
\ir write-cost-run.sql
\set variant 'cargoes_owner_client_id_status_created_at_id_idx'
\ir write-cost-run.sql
\set variant 'tracking_entries_corrects_id_key'
\ir write-cost-run.sql
\set variant 'vessel_positions_corrects_id_key'
\ir write-cost-run.sql
\set variant '(all indexes)'
\ir write-cost-run.sql
