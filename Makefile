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

.PHONY: build run lint fmt mocks sqlc \
	test test-unit test-integration test-e2e cover \
	migrate-up migrate-down migrate-new seed \
	deps-up docker-run docker-run-obs docker-down

build:
	go build -o bin/ ./cmd/api ./cmd/worker

run:
	$(LOAD_ENV) go run ./cmd/api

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

# go test exits 1 when the pattern matches no package, so skip it while test/e2e has no Go file.
test-e2e:
	@if find test/e2e -name '*.go' 2>/dev/null | grep -q .; then go test -tags e2e ./test/e2e/...; else echo "no e2e tests yet"; fi

cover:
	go test -tags integration -coverpkg=./internal/...,./pkg/...,./configs/... -coverprofile=coverage.out ./...

migrate-up:
	$(LOAD_ENV) $(MIGRATE) -path internal/infra/database/migrations -database "$$DATABASE_URL" up

migrate-down:
	$(LOAD_ENV) $(MIGRATE) -path internal/infra/database/migrations -database "$$DATABASE_URL" down 1

migrate-new:
	@test -n "$(name)" || { echo "usage: make migrate-new name=<migration_name>" >&2; exit 1; }
	$(MIGRATE) create -ext sql -dir internal/infra/database/migrations -seq "$(name)"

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
	docker compose up -d --build postgres migrate seed
	docker compose wait seed

docker-run:
	docker compose up -d --build --wait

docker-run-obs:
	docker compose --profile obs up -d --build --wait

docker-down:
	docker compose --profile obs down
