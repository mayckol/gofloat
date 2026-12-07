# Seed data

Demo data for local runs only. These files are never part of the migrations and never built into the binary.

- The `seed` service in `docker-compose.yml` (and `make seed`) applies every `*.sql` file here in name order with `psql -v ON_ERROR_STOP=1`. With no file it does nothing.
- It runs on every `make docker-run`, after `migrate` and before the APIs, against a database that survives `make docker-down`.
- So every seed file must be safe to run again: write rows with `INSERT ... ON CONFLICT DO NOTHING` (or an equivalent guard).
- A seed file that is not safe to repeat fails on the second `make docker-run`: `seed` exits non-zero and the APIs never start.
