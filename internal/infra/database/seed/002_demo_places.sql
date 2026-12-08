-- Use the exact demo client installed by 001. Preserve the warehouse and its
-- audit history if it has already been edited or deactivated.
DO $$
DECLARE
    warehouse_code CONSTANT varchar(16) := 'DEMO-WH01';
    operator_id CONSTANT uuid := '019af0d0-0000-7000-8000-000000000003';
    existing_owner uuid;
BEGIN
    INSERT INTO places (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
    SELECT warehouse_code, 'Demo Warehouse', 'warehouse', -23.930, -46.340, id, id, id
    FROM api_clients
    WHERE id = operator_id
        AND name = 'demo-operator'
        AND role = 'operator'
    ON CONFLICT (code) DO NOTHING;

    IF FOUND THEN
        RETURN;
    END IF;

    SELECT owner_client_id INTO existing_owner FROM places WHERE code = warehouse_code;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'cannot seed warehouse %: expected demo-operator client (%) with role operator',
            warehouse_code, operator_id;
    ELSIF existing_owner IS DISTINCT FROM operator_id THEN
        RAISE EXCEPTION 'cannot seed warehouse %: code collides with a place outside the demo operator catalog',
            warehouse_code;
    END IF;
END;
$$;
