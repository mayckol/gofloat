-- Three demo vessels, created by demo-fleet-admin, each with its first position:
--   Demo Aurora  at DEMO-WH01, the demo operator's private warehouse: a viewer key sees no facility for it,
--                the demo operator's key sees DEMO-WH01, and internal:read keys see the coordinates (Q34)
--   Demo Borealis at NLRTM, a public seaport
--   Demo Cygnus  at sea
-- They are registered at midnight 30 days before the first seed, so the demo voyages of 004 fit between then
-- and now. Fixed ids and ON CONFLICT DO NOTHING make a second run change nothing: moves and edits made
-- through the API are kept, and no position is added twice.
INSERT INTO vessels (id, name, capacity_tonnes, latitude, longitude, facility_code,
                     created_at, created_by, updated_at, updated_by)
VALUES ('019af0d0-0000-7000-8000-000000000101', 'Demo Aurora', 1200.000, 51.885000, 4.286000, 'DEMO-WH01',
        date_trunc('day', now()) - interval '30 days', '019af0d0-0000-7000-8000-000000000004',
        date_trunc('day', now()) - interval '30 days', '019af0d0-0000-7000-8000-000000000004'),
       ('019af0d0-0000-7000-8000-000000000102', 'Demo Borealis', 45000.000, 51.948000, 4.142000, 'NLRTM',
        date_trunc('day', now()) - interval '30 days', '019af0d0-0000-7000-8000-000000000004',
        date_trunc('day', now()) - interval '30 days', '019af0d0-0000-7000-8000-000000000004'),
       ('019af0d0-0000-7000-8000-000000000103', 'Demo Cygnus', 80000.500, 35.500000, -40.250000, NULL,
        date_trunc('day', now()) - interval '30 days', '019af0d0-0000-7000-8000-000000000004',
        date_trunc('day', now()) - interval '30 days', '019af0d0-0000-7000-8000-000000000004')
ON CONFLICT DO NOTHING;

INSERT INTO vessel_positions (id, vessel_id, latitude, longitude, facility_code, recorded_at, created_by)
SELECT p.id::uuid, v.id, v.latitude, v.longitude, v.facility_code, v.created_at, v.created_by
FROM (VALUES ('019af0d0-0000-7000-8000-000000000201', '019af0d0-0000-7000-8000-000000000101'),
             ('019af0d0-0000-7000-8000-000000000202', '019af0d0-0000-7000-8000-000000000102'),
             ('019af0d0-0000-7000-8000-000000000203', '019af0d0-0000-7000-8000-000000000103')) AS p(id, vessel_id)
JOIN vessels v ON v.id = p.vessel_id::uuid
WHERE NOT EXISTS (SELECT 1 FROM vessel_positions WHERE vessel_id = v.id)
ON CONFLICT DO NOTHING;
