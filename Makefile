# A variable already set in the caller's environment wins over the same name in .env.
# make would otherwise let the .env assignment replace the caller's value.
ENV_FILE_NAMES := $(shell sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' .env 2>/dev/null)
$(foreach v,$(ENV_FILE_NAMES),$(if $(filter environment,$(origin $(v))),$(eval _caller_$(v) := $$(value $(v)))))
-include .env
$(foreach v,$(ENV_FILE_NAMES),$(if $(filter-out undefined,$(origin _caller_$(v))),$(eval $(v) := $$(_caller_$(v)))))
export

# Use the installed golangci-lint when there is one, otherwise run the pinned version.
GOLANGCI_LINT := $(or $(shell command -v golangci-lint),go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0)

.PHONY: build run lint fmt mocks sqlc \
	test test-unit test-integration test-e2e cover \
	migrate-up migrate-down migrate-new seed \
	deps-up docker-run docker-run-obs docker-down

build:
	go build -o bin/ ./cmd/api ./cmd/worker

run:
	go run ./cmd/api

lint:
	$(GOLANGCI_LINT) run ./...

fmt:
	$(GOLANGCI_LINT) fmt ./...

mocks:
	go generate ./...

sqlc:
	sqlc generate

test: test-unit test-integration

test-unit:
	go test -short ./...

test-integration:
	go test -tags integration ./...

# go test exits 1 when the pattern matches no package, so skip it while test/e2e has no Go file.
test-e2e:
ifneq ($(shell find test/e2e -name '*.go' 2>/dev/null),)
	go test -tags e2e ./test/e2e/...
else
	@echo "no e2e tests yet"
endif

cover:
	go test -tags integration -coverpkg=./internal/... -coverprofile=coverage.out ./...

migrate-up:
	migrate -path db/migrations -database "$$DATABASE_URL" up

migrate-down:
	migrate -path db/migrations -database "$$DATABASE_URL" down 1

migrate-new:
	@test -n "$(name)" || { echo "usage: make migrate-new name=<migration_name>" >&2; exit 1; }
	migrate create -ext sql -dir db/migrations -seq "$(name)"

seed:
	for f in db/seed/*.sql; do psql "$$DATABASE_URL" -v ON_ERROR_STOP=1 -f "$$f" || exit 1; done

deps-up:
	docker compose up -d postgres kafka

docker-run:
	docker compose up -d --build

docker-run-obs:
	docker compose --profile obs up -d --build

docker-down:
	docker compose --profile obs down
