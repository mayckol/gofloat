-- For a dev or test database only: this deletes every issued client and key, with who disabled or
-- revoked them. A rollback of the code keeps this migration applied and never runs it.
DROP TABLE api_keys;
DROP TABLE api_clients;
DROP TYPE api_role;
