# Seed data

Demo data for local runs only. These files are never part of the migrations and never built into the binary.

- The `seed` service in `docker-compose.yml` (and `make seed`) applies every `*.sql` file here in name order with `psql -v ON_ERROR_STOP=1`. With no file it does nothing.
- It runs on every `make docker-run`, after `migrate` and before the APIs, against a database that survives `make docker-down`.
- So every seed file must be safe to run again: write rows with `INSERT ... ON CONFLICT DO NOTHING` (or an equivalent guard).
- A seed file that is not safe to repeat fails on the second `make docker-run`: `seed` exits non-zero and the APIs never start.

## Demo API clients and keys

`001_demo_api_clients.sql` creates one client per role (`demo-viewer`, `demo-tracker`, `demo-operator`, `demo-fleet-admin`, `demo-admin`) and one fixed `gf_test_` key for each. The keys are listed in `.env.example`; they are public and for development only.

- Only the SHA-256 of each key's 32 secret bytes is stored, as `secret_hash`. Changing a key here means changing its line in `.env.example` too: an integration test checks that every key there authenticates as its client and role.
- A key gets `expires_at` = 90 days after the first seed. Later runs insert nothing, so they never renew it: a demo key that expired stays expired, and one that was revoked stays revoked.
- `make docker-down` keeps the database, and the keys with it. For fresh keys, run `docker compose down -v` (it deletes the dev database) and then `make docker-run`.

## Demo facility

`002_demo_facilities.sql` adds `DEMO-WH01`, a private warehouse owned by `demo-operator`. The demo viewer key gets `404` for it and the demo tracker, fleet admin and admin keys see it (`internal:read`). The 20 public seaports come from migration `000003`, not from the seed. A second run keeps the warehouse as it is, edits included.

## Demo vessels

`003_demo_vessels.sql` adds three vessels, each with its first position: `Demo Aurora` at `DEMO-WH01`, `Demo Borealis` at `NLRTM` and `Demo Cygnus` at sea. Reading `Demo Aurora` shows the three views of a location (Q34): the demo viewer key sees no facility, the demo operator key sees `DEMO-WH01`, and keys with `internal:read` also see the coordinates. A second run adds nothing, so moves and edits made through the API are kept.
