# Shell prefix for the recipes that need the values of .env (run, migrate-up, migrate-down).
# It reads .env as plain NAME=value lines, not as make syntax: values are used as written,
# with no quote removal, no $ expansion and no trailing comments. A variable already set
# in the caller's environment wins over the same name in .env, also when it is set but empty.
# A trailing carriage return (CRLF line endings) is removed from each line.
# If .env defines a name twice, the first definition wins, and `export X=` lines are ignored.
LOAD_ENV = if [ -f .env ]; then \
		while IFS= read -r line || [ -n "$$line" ]; do \
			line=$${line%$$(printf '\r')}; \
			case "$$line" in [A-Za-z_]*=*) ;; *) continue ;; esac; \
			name=$${line%%=*}; \
			case "$$name" in *[!A-Za-z0-9_]*) continue ;; esac; \
			printenv "$$name" > /dev/null || export "$$name=$${line\#*=}"; \
		done < .env; \
	fi;

# The pinned version keeps `make lint` the same on every machine.
# To use another binary: make lint GOLANGCI_LINT=golangci-lint
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0

# Pinned like golangci-lint, so `make sqlc` needs no sqlc on the host and generates the same code everywhere.
SQLC ?= go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1

# Pinned to the golang-migrate version in go.mod, built with its postgres driver, so the migrate
# targets need no migrate on the host. Its default migrations table, schema_migrations, is the one
# `api migrate` (database.Migrate) writes, so both see the same version.
MIGRATE ?= go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1

.PHONY: build run run-worker run-demo lint fmt mocks sqlc \
	test test-unit test-integration test-e2e cover \
	migrate-up migrate-down migrate-new seed \
	client-create client-disable key-create key-revoke \
	deps-up docker-run docker-run-obs docker-down docker-test-up docker-test-down \
	bench-up bench-seed bench-sql bench-down load

build:
	go build -o bin/ ./cmd/api ./cmd/worker ./cmd/demo

run:
	$(LOAD_ENV) go run ./cmd/api

# The worker beside `make run`: the outbox relay, the audit consumer and the cleanup. Its /metrics,
# /livez and /readyz listen on 9465, so it does not clash with the api's 9464.
run-worker:
	export METRICS_PORT=9465; $(LOAD_ENV) go run ./cmd/worker

# The demo web UI on :8081 (DEMO_HTTP_PORT), calling the api of `make run` at DEMO_API_URL with the demo keys of .env.
run-demo:
	$(LOAD_ENV) go run ./cmd/demo

lint:
	$(GOLANGCI_LINT) run ./...

fmt:
	$(GOLANGCI_LINT) fmt ./...

mocks:
	go generate ./...

sqlc:
	$(SQLC) generate

# test-integration also runs the untagged tests, so it already covers unit + integration in one run.
test: test-integration

test-unit:
	go test -short ./...

test-integration:
	go test -tags integration ./...

# The e2e tests go through nginx of the e2e stack (make docker-test-up) at E2E_BASE_URL.
test-e2e:
	go test -count=1 -tags e2e ./test/e2e/...

# Unit + integration coverage of our own code: generated sqlc code, mocks and the test binary helper are
# left out of coverage.out, and the target fails below COVER_MIN percent. CI runs it with GOTESTFLAGS=-race.
COVER_MIN ?= 80
cover:
	go test $(GOTESTFLAGS) -tags integration -coverpkg=./internal/...,./pkg/...,./configs/... -coverprofile=coverage.out ./...
	@grep -v -E '/internal/infra/database/sqlc/|/mocks/|/internal/testbin/' coverage.out > coverage.out.tmp && mv coverage.out.tmp coverage.out
	@go tool cover -func=coverage.out | awk -v min=$(COVER_MIN) '/^total:/ { sub("%", "", $$3); print "coverage: " $$3 "% (minimum " min "%)"; if ($$3 + 0 < min) { print "coverage is below the minimum"; exit 1 } }'

migrate-up:
	$(LOAD_ENV) $(MIGRATE) -path internal/infra/database/migrations -database "$$DATABASE_URL" up

migrate-down:
	$(LOAD_ENV) $(MIGRATE) -path internal/infra/database/migrations -database "$$DATABASE_URL" down 1

migrate-new:
	@test -n "$(name)" || { echo "usage: make migrate-new name=<migration_name>" >&2; exit 1; }
	$(MIGRATE) create -ext sql -dir internal/infra/database/migrations -seq "$(name)"

# API clients and keys, run in api-1 next to the live server. -T gives the command no terminal, so
# its stderr stays apart from stdout, and the recipes are not echoed: the only stdout line of
# key-create is the key, also from a script.
client-create:
	@test -n "$(name)" && test -n "$(role)" || { echo "usage: make client-create name=<name> role=<role>" >&2; exit 1; }
	@docker compose exec -T api-1 /api client create --name "$(name)" --role "$(role)"

client-disable:
	@test -n "$(name)" && test -n "$(by)" || { echo "usage: make client-disable name=<name> by=<person>" >&2; exit 1; }
	@docker compose exec -T api-1 /api client disable --name "$(name)" --by "$(by)"

key-create:
	@test -n "$(client)" || { echo "usage: make key-create client=<name> [ttl=<duration>] [env=live|test]" >&2; exit 1; }
	@docker compose exec -T api-1 /api key create --client "$(client)" $(if $(ttl),--ttl "$(ttl)") $(if $(env),--env "$(env)")

key-revoke:
	@test -n "$(key_id)" && test -n "$(by)" || { echo "usage: make key-revoke key_id=<key_id> by=<person>" >&2; exit 1; }
	@docker compose exec -T api-1 /api key revoke "$(key_id)" --by "$(by)"

# The seed service runs psql in its container, after migrate (its dependency), so the host needs no psql.
# The build comes first: migrate then runs the migrations of the checked-out code, never an old
# gofloat:dev, and compose never tries to pull one.
seed:
	docker compose build migrate
	docker compose run --rm seed

# Only what `make run` needs: postgres, migrated and seeded, without the APIs or nginx.
# No --wait: it fails as soon as it sees seed exited, even with code 0, since nothing selected here
# depends on seed. `up -d` still fails when migrate fails (seed waits for it to complete), and
# `wait seed` waits for the seed to end and exits with its code.
deps-up:
	docker compose up -d --build postgres migrate seed kafka
	docker compose wait seed
	docker compose up -d --wait kafka

docker-run:
	docker compose up -d --build --wait

docker-run-obs:
	docker compose --profile obs up -d --build --wait

docker-down:
	docker compose --profile obs down

# The e2e stack of docker-compose.test.yml, as its own project with an in-memory database. Stop the dev
# stack first: both use the same fixed subnet.
TEST_COMPOSE = docker compose -p gofloat-test -f docker-compose.yml -f docker-compose.test.yml

docker-test-up:
	$(TEST_COMPOSE) up -d --build --wait

docker-test-down:
	$(TEST_COMPOSE) down

# The benchmark stack (docker-compose.bench.yml) with the obs profile, as its own compose project.
BENCH_COMPOSE = docker compose -p gofloat-bench -f docker-compose.yml -f docker-compose.bench.yml --profile obs
# 1 loads the volumes of docs/entities.md (about 18 million rows); 0.1 is a tenth of them.
BENCH_SCALE ?= 1
# A k6 scenario of test/load, run in the pinned k6 image against nginx on the host.
SCENARIO ?= ratelimit

bench-up:
	$(BENCH_COMPOSE) up -d --build --wait

bench-seed:
	$(BENCH_COMPOSE) exec -T postgres sh -c 'psql -U "$$POSTGRES_USER" -d "$$POSTGRES_DB" -v scale=$(BENCH_SCALE)' < test/load/bench-seed.sql

# Runs a script of test/load on the bench database: explain.sql (query plans) or write-cost.sql. The folder
# is copied into the container first, because write-cost.sql includes write-cost-run.sql.
SQL ?= test/load/explain.sql

bench-sql:
	$(BENCH_COMPOSE) cp test/load postgres:/tmp/
	$(BENCH_COMPOSE) exec -T postgres sh -c 'psql -U "$$POSTGRES_USER" -d "$$POSTGRES_DB" -f /tmp/load/$(notdir $(SQL))'

bench-down:
	$(BENCH_COMPOSE) down -v

load:
	docker run --rm --network host -v $(CURDIR)/test/load:/scripts:ro -v $(CURDIR)/.env.example:/env.example:ro \
		-e BASE_URL=$${BASE_URL:-http://127.0.0.1:8080} -e MODE=$${MODE:-spread} grafana/k6:2.4.0 run /scripts/$(SCENARIO).js
