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

`003_demo_vessels.sql` adds three vessels, each with its first position: `Demo Aurora` at `DEMO-WH01`, `Demo Borealis` at `NLRTM` and `Demo Cygnus` at sea. They and the warehouse are dated midnight 30 days before the first seed, so the demo voyages of `004` fit between then and now. Reading `Demo Aurora` shows the three views of a location (Q34): the demo viewer key sees no facility, the demo operator key sees `DEMO-WH01`, and keys with `internal:read` also see the coordinates. A second run adds nothing, so moves and edits made through the API are kept.

## Demo cargoes

`004_demo_cargoes.sql` books four cargoes for `demo-operator`, one per status, and writes what the API would have written for them: the tracking entry of each booking and status change (the origin for `created`, the destination for `delivered`, the vessel's location otherwise), one outbox event per status change, and the vessel moves of the voyages, reported by `demo-tracker`. Times count from the vessels' date in `003`, so the history is in the past and in order.

| Cargo | Status | Vessel and route | Its history shows |
|---|---|---|---|
| `019af0d0-0000-7000-8000-000000000301` | `delivered` | `Demo Borealis`, `NLRTM` → `DEHAM` | created, in transit, departure from `NLRTM`, arrival at `DEHAM`, delivered |
| `019af0d0-0000-7000-8000-000000000302` | `in_transit` | `Demo Cygnus`, `USNYC` → `NLRTM`, at sea now | created, in transit, departure from `USNYC`; an entry of the operator corrected by the tracker (Q41) and an internal entry of the tracker (Q34) |
| `019af0d0-0000-7000-8000-000000000303` | `cancelled` | `Demo Aurora`, `DEMO-WH01` → `BEANR` | created, cancelled while pending |
| `019af0d0-0000-7000-8000-000000000304` | `pending` | `Demo Aurora`, `DEMO-WH01` → `GBFXT` | created |

- The demo operator key lists the four and reads their history in the customer view: facilities only, departures and arrivals instead of the vessel's positions, the corrected entry replaced by its correction, no internal entry. It sees `DEMO-WH01`, its own warehouse.
- The demo tracker, fleet admin and admin keys list the four too and read the internal view: coordinates, every vessel position of the transit, the internal entry, and `corrects_id` / `corrected_by` on the correction.
- The demo viewer key lists none: a viewer cannot book (no `cargoes:write`), so no demo cargo belongs to it, and the operator's cargo answers `404` for it (Q28).
- The vessels end where their last move left them, each version raised by one per move: `Demo Borealis` back at `NLRTM`, `Demo Cygnus` at sea, `Demo Aurora` still at `DEMO-WH01`.
- The four outbox events (`019af0d0-0000-7000-8000-000000000601` to `…0604`) are unpublished. At start-up the worker publishes them to Kafka (`cargo.status_changed`) and the consumer stores them in `cargo_events`, so seconds after `make docker-run` the outbox has nothing unpublished and `cargo_events` holds four rows. The seed never writes `cargo_events` itself.

The file is one statement that runs once: a second run finds cargo `…0301` and inserts nothing, so changes made through the API are kept. On a database whose demo vessels changed since `003` (moved, edited, deleted, or booked through the API), or that `003` seeded 25 days ago or less, it inserts nothing and prints a notice; `docker compose down -v` and `make docker-run` start a fresh database with all the demo data.
