-- Test-only sqlc input: it proves the numeric override of sqlc.yaml through generated code.
-- Like a migration, it names no schema and creates no extension, so a test can run it inside
-- its own schema.
CREATE TABLE coordinates (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    lat numeric(9,6) NOT NULL,
    lon numeric(9,6)
);
