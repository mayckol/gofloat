-- A private warehouse of the demo operator client (demo-operator), created by demo-fleet-admin. Only
-- that client and the platform's systems (internal:read) see it, from midnight 30 days before the first
-- seed, as the demo vessels (003). ON CONFLICT DO NOTHING makes a second run change nothing: edits made
-- through the API are kept.
INSERT INTO facilities (code, name, kind, latitude, longitude, owner_client_id, created_at, created_by, updated_at, updated_by)
VALUES ('DEMO-WH01', 'Demo Operator Warehouse', 'warehouse', 51.885000, 4.286000,
        '019af0d0-0000-7000-8000-000000000003', date_trunc('day', now()) - interval '30 days',
        '019af0d0-0000-7000-8000-000000000004', date_trunc('day', now()) - interval '30 days',
        '019af0d0-0000-7000-8000-000000000004')
ON CONFLICT DO NOTHING;
