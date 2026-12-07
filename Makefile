# Shell prefix for the recipes that need the values of .env (run, migrate-up, migrate-down, seed).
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
	$(LOAD_ENV) migrate -path internal/infra/database/migrations -database "$$DATABASE_URL" up

migrate-down:
	$(LOAD_ENV) migrate -path internal/infra/database/migrations -database "$$DATABASE_URL" down 1

migrate-new:
	@test -n "$(name)" || { echo "usage: make migrate-new name=<migration_name>" >&2; exit 1; }
	migrate create -ext sql -dir internal/infra/database/migrations -seq "$(name)"

seed:
	$(LOAD_ENV) for f in internal/infra/database/seed/*.sql; do [ -e "$$f" ] || continue; psql "$$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$$f" || exit 1; done

deps-up:
	docker compose up -d postgres kafka

docker-run:
	docker compose up -d --build --wait

docker-run-obs:
	docker compose --profile obs up -d --build --wait

docker-down:
	docker compose --profile obs down
