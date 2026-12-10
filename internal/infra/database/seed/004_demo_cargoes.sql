-- Four cargoes of the demo operator client (demo-operator), one per status, with the rows the API would
-- have written for them: each booking and status change with its tracking entry (Q35, A7), each status
-- change with its outbox event (unpublished: the worker publishes it to Kafka at start-up and the consumer
-- stores it in cargo_events), and the vessel moves of their voyages (demo-tracker reports them):
--   ...0301 delivered   Demo Borealis: NLRTM -> DEHAM, then the vessel sails back to NLRTM
--   ...0302 in_transit  Demo Cygnus: USNYC -> NLRTM, at sea now; a customer entry corrected by the
--                       tracker (Q41) and an internal entry of the tracker (Q34)
--   ...0303 cancelled   Demo Aurora: DEMO-WH01 -> BEANR, cancelled while pending
--   ...0304 pending     Demo Aurora: DEMO-WH01 -> GBFXT
-- Times count from the demo vessels' registration (003), 30 days before the first seed, so the history
-- is in the past and in order. Demo Aurora stays at DEMO-WH01 (Q34 demo of 003).
-- It runs once, as one statement: a second run, or a database whose demo vessels changed since 003 or that
-- 003 registered 25 days ago or less, inserts nothing, so changes made through the API are kept.
DO $seed$
DECLARE
    demo_operator constant uuid := '019af0d0-0000-7000-8000-000000000003';
    demo_tracker constant uuid := '019af0d0-0000-7000-8000-000000000002';
    aurora constant uuid := '019af0d0-0000-7000-8000-000000000101';
    borealis constant uuid := '019af0d0-0000-7000-8000-000000000102';
    cygnus constant uuid := '019af0d0-0000-7000-8000-000000000103';
    start timestamptz;
BEGIN
    IF EXISTS (SELECT 1 FROM cargoes WHERE id = '019af0d0-0000-7000-8000-000000000301') THEN
        RETURN;
    END IF;
    SELECT max(v.created_at) INTO start FROM vessels v
    WHERE v.id IN (aurora, borealis, cygnus) AND v.version = 1 AND v.deleted_at IS NULL
      AND (SELECT count(*) FROM vessel_positions p WHERE p.vessel_id = v.id) = 1
    HAVING count(*) = 3;
    IF start IS NULL OR start + interval '25 days' >= now()
        OR EXISTS (SELECT 1 FROM cargoes WHERE vessel_id IN (aurora, borealis, cygnus)) THEN
        RAISE NOTICE 'demo cargoes skipped: the demo vessels are not as 003 left them more than 25 days ago';
        RETURN;
    END IF;

    -- A move to a facility takes the facility's coordinates.
    INSERT INTO vessel_positions (id, vessel_id, latitude, longitude, facility_code, recorded_at, created_by)
    SELECT p.id::uuid, p.vessel_id, coalesce(f.latitude, p.latitude), coalesce(f.longitude, p.longitude), f.code,
           start + p.moved::interval, demo_tracker
    FROM (VALUES
        ('019af0d0-0000-7000-8000-000000000501', borealis, 53.400000, 6.200000, NULL, '3 days 12 hours'),
        ('019af0d0-0000-7000-8000-000000000502', borealis, NULL, NULL, 'DEHAM', '4 days'),
        ('019af0d0-0000-7000-8000-000000000503', borealis, 53.800000, 6.000000, NULL, '6 days'),
        ('019af0d0-0000-7000-8000-000000000504', borealis, NULL, NULL, 'NLRTM', '8 days'),
        ('019af0d0-0000-7000-8000-000000000505', cygnus, NULL, NULL, 'USNYC', '10 days'),
        ('019af0d0-0000-7000-8000-000000000506', cygnus, 41.000000, -60.000000, NULL, '13 days'),
        ('019af0d0-0000-7000-8000-000000000507', cygnus, 44.500000, -40.000000, NULL, '15 days'),
        ('019af0d0-0000-7000-8000-000000000508', cygnus, 47.000000, -25.000000, NULL, '17 days')
    ) AS p (id, vessel_id, latitude, longitude, facility, moved)
    LEFT JOIN facilities f ON f.code = p.facility;

    -- Each move set the vessel's location and raised its version by one.
    UPDATE vessels v
    SET (latitude, longitude, facility_code, updated_at, updated_by) = (
            SELECT p.latitude, p.longitude, p.facility_code, p.recorded_at, p.created_by FROM vessel_positions p
            WHERE p.vessel_id = v.id ORDER BY p.recorded_at DESC, p.id DESC LIMIT 1),
        version = (SELECT count(*) FROM vessel_positions p WHERE p.vessel_id = v.id)
    WHERE v.id IN (borealis, cygnus);

    -- Booked by the operator; each status change raised the version by one.
    INSERT INTO cargoes (id, description, weight_tonnes, status, vessel_id,
                         origin_latitude, origin_longitude, origin_facility_code,
                         destination_latitude, destination_longitude, destination_facility_code,
                         owner_client_id, version, created_at, created_by, updated_at, updated_by)
    SELECT c.id::uuid, c.description, c.weight, c.status::cargo_status, c.vessel_id,
           o.latitude, o.longitude, o.code, d.latitude, d.longitude, d.code,
           demo_operator, c.version, start + c.booked::interval, demo_operator, start + c.changed::interval, c.changed_by
    FROM (VALUES
        ('019af0d0-0000-7000-8000-000000000301', 'Steel coils', 12500.250, 'delivered', borealis, 'NLRTM', 'DEHAM',
         3, '2 days', '4 days 6 hours', demo_tracker),
        ('019af0d0-0000-7000-8000-000000000302', 'Coffee beans', 18000.000, 'in_transit', cygnus, 'USNYC', 'NLRTM',
         2, '11 days', '12 days', demo_tracker),
        ('019af0d0-0000-7000-8000-000000000303', 'Office furniture', 400.000, 'cancelled', aurora, 'DEMO-WH01', 'BEANR',
         2, '20 days', '21 days', demo_operator),
        ('019af0d0-0000-7000-8000-000000000304', 'Machine parts', 250.500, 'pending', aurora, 'DEMO-WH01', 'GBFXT',
         1, '25 days', '25 days', demo_operator)
    ) AS c (id, description, weight, status, vessel_id, origin, destination, version, booked, changed, changed_by)
    JOIN facilities o ON o.code = c.origin
    JOIN facilities d ON d.code = c.destination;

    -- created takes the origin, delivered the destination, and the other status changes the vessel's
    -- location (Q35, A7); a manual entry of the owner is for the customer, one of the tracker internal
    -- (Q34); the correction takes the corrected entry's visibility and recorded_at (Q41).
    INSERT INTO tracking_entries (id, cargo_id, vessel_id, latitude, longitude, facility_code, status_at_time,
                                  source, visibility, note, recorded_at, corrects_id, created_by)
    SELECT e.id::uuid, e.cargo_id::uuid, e.vessel_id, coalesce(f.latitude, e.latitude), coalesce(f.longitude, e.longitude),
           f.code, e.status::cargo_status, e.source::tracking_source, e.visibility::tracking_visibility, e.note,
           start + e.recorded::interval, e.corrects::uuid, e.created_by
    FROM (VALUES
        ('019af0d0-0000-7000-8000-000000000401', '019af0d0-0000-7000-8000-000000000301', borealis, NULL, NULL, 'NLRTM',
         'pending', 'created', 'customer', NULL, '2 days', NULL, demo_operator),
        ('019af0d0-0000-7000-8000-000000000402', '019af0d0-0000-7000-8000-000000000301', borealis, NULL, NULL, 'NLRTM',
         'in_transit', 'status_change', 'customer', NULL, '3 days', NULL, demo_tracker),
        ('019af0d0-0000-7000-8000-000000000403', '019af0d0-0000-7000-8000-000000000301', borealis, NULL, NULL, 'DEHAM',
         'delivered', 'status_change', 'customer', NULL, '4 days 6 hours', NULL, demo_tracker),
        ('019af0d0-0000-7000-8000-000000000404', '019af0d0-0000-7000-8000-000000000302', cygnus, NULL, NULL, 'USNYC',
         'pending', 'created', 'customer', NULL, '11 days', NULL, demo_operator),
        ('019af0d0-0000-7000-8000-000000000405', '019af0d0-0000-7000-8000-000000000302', cygnus, NULL, NULL, 'USNYC',
         'in_transit', 'status_change', 'customer', NULL, '12 days', NULL, demo_tracker),
        ('019af0d0-0000-7000-8000-000000000406', '019af0d0-0000-7000-8000-000000000302', cygnus, 41.800000, -5.200000, NULL,
         'in_transit', 'manual', 'customer', 'The shipper''s agent checked the container seals: intact', '14 days', NULL,
         demo_operator),
        ('019af0d0-0000-7000-8000-000000000407', '019af0d0-0000-7000-8000-000000000302', cygnus, 45.900000, -33.000000, NULL,
         'in_transit', 'manual', 'internal', 'Heavy weather: speed reduced, arrival date unchanged', '16 days', NULL,
         demo_tracker),
        ('019af0d0-0000-7000-8000-000000000408', '019af0d0-0000-7000-8000-000000000302', cygnus, 41.800000, -52.000000, NULL,
         'in_transit', 'correction', 'customer', 'The longitude is -52.0, not -5.2', '14 days',
         '019af0d0-0000-7000-8000-000000000406', demo_tracker),
        ('019af0d0-0000-7000-8000-000000000409', '019af0d0-0000-7000-8000-000000000303', aurora, NULL, NULL, 'DEMO-WH01',
         'pending', 'created', 'customer', NULL, '20 days', NULL, demo_operator),
        ('019af0d0-0000-7000-8000-000000000410', '019af0d0-0000-7000-8000-000000000303', aurora, NULL, NULL, 'DEMO-WH01',
         'cancelled', 'status_change', 'customer', NULL, '21 days', NULL, demo_operator),
        ('019af0d0-0000-7000-8000-000000000411', '019af0d0-0000-7000-8000-000000000304', aurora, NULL, NULL, 'DEMO-WH01',
         'pending', 'created', 'customer', NULL, '25 days', NULL, demo_operator)
    ) AS e (id, cargo_id, vessel_id, latitude, longitude, facility, status, source, visibility, note, recorded, corrects,
            created_by)
    LEFT JOIN facilities f ON f.code = e.facility
    ORDER BY e.id;

    -- One event per status change, at the time of its status_change entry, with the payload of
    -- messaging.EncodeStatusEvent and no trace context, in time order: the relay publishes by outbox id.
    INSERT INTO outbox (event_id, aggregate_id, type, payload, created_at, trace_context)
    SELECT e.id::uuid, t.cargo_id, 'cargo.status_changed',
           jsonb_build_object('event_id', e.id, 'cargo_id', t.cargo_id, 'old_status', e.old_status,
                              'new_status', t.status_at_time,
                              'occurred_at', to_char(t.recorded_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')),
           t.recorded_at, '{}'
    FROM (VALUES
        ('019af0d0-0000-7000-8000-000000000601', '019af0d0-0000-7000-8000-000000000402', 'pending'),
        ('019af0d0-0000-7000-8000-000000000602', '019af0d0-0000-7000-8000-000000000403', 'in_transit'),
        ('019af0d0-0000-7000-8000-000000000603', '019af0d0-0000-7000-8000-000000000405', 'pending'),
        ('019af0d0-0000-7000-8000-000000000604', '019af0d0-0000-7000-8000-000000000410', 'pending')
    ) AS e (id, entry_id, old_status)
    JOIN tracking_entries t ON t.id = e.entry_id::uuid
    ORDER BY t.recorded_at;
END
$seed$;
