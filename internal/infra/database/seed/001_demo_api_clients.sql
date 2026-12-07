-- One demo client per role, each with one fixed test key. The keys are public (listed in
-- .env.example) and for local runs only. ON CONFLICT DO NOTHING makes a second run change nothing:
-- a demo key keeps the expires_at of its first insert, 90 days later, and a revoked or expired
-- demo key stays so. secret_hash is the SHA-256 of the key's 32 secret bytes, in hex.
INSERT INTO api_clients (id, name, role) VALUES
    ('019af0d0-0000-7000-8000-000000000001', 'demo-viewer', 'viewer'),
    ('019af0d0-0000-7000-8000-000000000002', 'demo-tracker', 'tracker'),
    ('019af0d0-0000-7000-8000-000000000003', 'demo-operator', 'operator'),
    ('019af0d0-0000-7000-8000-000000000004', 'demo-fleet-admin', 'fleet_admin'),
    ('019af0d0-0000-7000-8000-000000000005', 'demo-admin', 'admin')
ON CONFLICT DO NOTHING;

INSERT INTO api_keys (key_id, env, client_id, secret_hash, created_at, expires_at, updated_at)
SELECT key_id, 'test', client_id::uuid, decode(secret_hash, 'hex'), now(), now() + interval '90 days', now()
FROM (VALUES
    ('DemoViewer01', '019af0d0-0000-7000-8000-000000000001', '3800207f892741865a44cf3002a07db0ee26fdacb27551afb967b5f65860ec42'),
    ('DemoTracker1', '019af0d0-0000-7000-8000-000000000002', 'a0c3f3c82e9efa8d4ec65091c4ab13ba4a3df0bb3ce91031b4cdd2e8c7383aa5'),
    ('DemoOperator', '019af0d0-0000-7000-8000-000000000003', '47303474f73f9f6a567681d640374bf5076f4ff3cb3dd46f84a24b1e0e5f6cfa'),
    ('DemoFleetAdm', '019af0d0-0000-7000-8000-000000000004', '1559c168167b3aa8cafd7ecd3b15095cac2611eee37e3595ae6a0e1c4ebf8416'),
    ('DemoAdmin001', '019af0d0-0000-7000-8000-000000000005', '220548d32e71359c468a0d9b3d1222d6aafc7b21e2980bfcfa1869f311b75c2b')
) AS demo_keys (key_id, client_id, secret_hash)
ON CONFLICT DO NOTHING;
