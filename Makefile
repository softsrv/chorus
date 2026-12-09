APP_NAME         := chorus
BIN_DIR          := ./bin

# The Makefile never reads .env (the app loads it itself; see ENV_FILE in
# .env.example). The database URLs below default to the local docker compose
# stack; set them in the environment to point elsewhere, e.g.
# `DATABASE_URL=postgres://... make migrate-up` against production.
DATABASE_URL      ?= postgres://chorus:chorus@localhost:5433/chorus?sslmode=disable
TEST_DATABASE_URL ?= postgres://chorus:chorus@localhost:5433/chorus_test?sslmode=disable
# Exported so integration and system tests (which read TEST_DATABASE_URL) see it.
export TEST_DATABASE_URL

.PHONY: dev run build test test-js test-ci-scripts test-integration test-system test-system-image test-cover boundaries fmt fmt-check vet lint lint-fixtures vulncheck secret-scan mod-verify sqlc-check check \
        services-up services-down services-reset \
        daisyui-install tailwind tailwind-watch app \
        migrate-up migrate-down migrate-create migrate-status require-test-db migrate-test migrate-roundtrip-test \
        sqlc-generate docker-build prod clean

## ── Development ─────────────────────────────────────────────────────────────

# Full hot-reload: Postgres + smtp4dev, migrate, build the CSS once, then the
# app container (air watching the bind-mounted source) detached. Run
# `make tailwind-watch` in another terminal while editing web client styles.
dev: services-up migrate-up tailwind
	docker compose up -d --build app

# Postgres + smtp4dev only (the app container is started by dev/run).
services-up:
	docker compose up -d --wait postgres smtp4dev

services-down:
	docker compose down

# Destroys the local database volume.
services-reset:
	docker compose down -v

# App container in the foreground with hot reload; Ctrl-C stops it.
app:
	docker compose up --build app

# One-off app container without hot reload.
run:
	docker compose run --rm --build --service-ports app go run ./cmd/app

build:
	go build -ldflags="-s -w" -o $(BIN_DIR)/$(APP_NAME) ./cmd/app

## ── Quality ──────────────────────────────────────────────────────────────────

test:
	go test -race ./...

# Web client unit tests: the client JS modules against a minimal DOM and a stubbed fetch.
test-js:
	node --test web/jstest/*.test.mjs

# Offline CI script tests: Node 22+ only (the ci.yml shape test is Go: internal/archtest/ci_shape_test.go).
test-ci-scripts:
	node --test .github/scripts/*.test.mjs

# Integration tests run against TEST_DATABASE_URL (the chorus_test database).
test-integration: migrate-test migrate-roundtrip-test
	go test -race -tags integration -timeout 20m -p 1 ./...

# System tests exec the built binary (or test the Docker image when SYSTEST_IMAGE is set).
# tailwind first: the binary embeds the generated stylesheet the tests assert.
test-system: migrate-test tailwind
	go test -race -tags systest -p 1 ./systest/...

# test-system-image builds the image and runs system tests against it (Linux-only: uses host networking).
# SYSTEST_IMAGE_TAG names the built image; CI's image job passes the sha tag it then pushes.
SYSTEST_IMAGE_TAG ?= chorus:systest
test-system-image: migrate-test
	docker build -t $(SYSTEST_IMAGE_TAG) .
	SYSTEST_IMAGE=$(SYSTEST_IMAGE_TAG) go test -tags systest -p 1 ./systest/...

test-cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out

boundaries:
	go test -run 'TestImportBoundaries|TestWebClientImportsStayInWeb|TestCodeowners' ./internal/archtest/

fmt:
	gofmt -w .

fmt-check:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out" >&2; exit 1; fi

vet:
	go vet ./...
	go vet -tags integration ./...
	go vet -tags systest ./...

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --config .golangci.yml
	@output=$$(go test -count=1 -v -run '^TestNoUncheckedTypeAssertions$$' ./internal/archtest/) || { printf '%s\n' "$$output"; exit 1; }; \
	case "$$output" in \
	  *'--- PASS: TestNoUncheckedTypeAssertions ('*) ;; \
	  *) printf 'assertion guard did not run\n%s\n' "$$output"; exit 1 ;; \
	esac

lint-fixtures:
	bash scripts/test-go-error-lint.sh

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...

# GITLEAKS and SQLC default to building the pinned version with go run. CI
# overrides them with the same versions' checksummed release binaries
# (.github/workflows/ci.yml) to skip the compile; bump both places together.
GITLEAKS_VERSION ?= 8.24.0
GITLEAKS ?= go run github.com/zricethezav/gitleaks/v8@v$(GITLEAKS_VERSION)
secret-scan:
	$(GITLEAKS) git --redact --config .gitleaks.toml

mod-verify:
	go mod download && go mod verify

# Local equivalent of the required CI checks.
check: boundaries vet test test-js test-ci-scripts test-integration test-system vulncheck secret-scan fmt-check lint lint-fixtures sqlc-check mod-verify

## ── CSS ──────────────────────────────────────────────────────────────────────

# The DaisyUI .mjs bundles are committed next to app.css so the @plugin
# directive resolves in CI and Docker builds. To upgrade, bump
# DAISYUI_VERSION, run this, and commit the result.
DAISYUI_VERSION ?= 5.5.20
daisyui-install:
	curl -fsSLo web/static/css/daisyui.mjs \
	  https://github.com/saadeghi/daisyui/releases/download/v$(DAISYUI_VERSION)/daisyui.mjs
	curl -fsSLo web/static/css/daisyui-theme.mjs \
	  https://github.com/saadeghi/daisyui/releases/download/v$(DAISYUI_VERSION)/daisyui-theme.mjs
	@echo "DaisyUI $(DAISYUI_VERSION) downloaded to web/static/css/"

tailwind:
	tailwindcss -i ./web/static/css/app.css -o ./web/static/css/dist/app.css --minify

tailwind-watch:
	tailwindcss -i ./web/static/css/app.css -o ./web/static/css/dist/app.css --watch

## ── Database ─────────────────────────────────────────────────────────────────

migrate-up:
	migrate -path db/migrations -database "$(DATABASE_URL)" up

migrate-down:
	migrate -path db/migrations -database "$(DATABASE_URL)" down 1

# Every target that touches the test database needs a non-empty
# TEST_DATABASE_URL (it defaults to the compose stack's chorus_test). Fail fast
# if the environment blanked it, rather than running migrate against "".
require-test-db:
	@test -n "$(TEST_DATABASE_URL)" || { echo "TEST_DATABASE_URL is empty: unset it to use the local compose default, or set it in the environment" >&2; exit 1; }

# Migrates the way CI does (go run, pinned), so no migrate binary is needed.
migrate-test: require-test-db
	go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1 -path db/migrations -database "$(TEST_DATABASE_URL)" up

migrate-roundtrip-test: require-test-db
	@url='$(TEST_DATABASE_URL)'; u="$${url%%\?*}"; db="$${u##*/}"; case "$$db" in *_test) ;; *) echo "migrate-roundtrip-test: refusing to run: TEST_DATABASE_URL database name must end in _test (got '$$db')" >&2; exit 1;; esac
	# Start from an empty schema when psql is available: rows left by earlier
	# integration runs (for example admin points awards) make some down
	# migrations refuse to run. CI starts from a fresh database, so it needs
	# no reset. migrate drop is not enough: it leaves SQL functions behind.
	@if command -v psql >/dev/null 2>&1; then \
		PGOPTIONS=--client-min-messages=warning psql -q -v ON_ERROR_STOP=1 "$(TEST_DATABASE_URL)" -c 'DROP SCHEMA public CASCADE' -c 'CREATE SCHEMA public' \
		&& echo "migrate-roundtrip-test: reset the test database schema"; \
	else echo "migrate-roundtrip-test: psql not found; not resetting the test database"; fi
	go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1 -path db/migrations -database "$(TEST_DATABASE_URL)" up
	go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1 -path db/migrations -database "$(TEST_DATABASE_URL)" down -all
	go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1 -path db/migrations -database "$(TEST_DATABASE_URL)" up

migrate-create:
	@test -n "$(NAME)" || (echo "Usage: make migrate-create NAME=<name>" && exit 1)
	migrate create -ext sql -dir db/migrations -seq $(NAME)

migrate-status:
	migrate -path db/migrations -database "$(DATABASE_URL)" version

sqlc-generate:
	sqlc generate -f db/sqlc.yaml

SQLC_VERSION ?= 1.31.1
SQLC ?= go run github.com/sqlc-dev/sqlc/cmd/sqlc@v$(SQLC_VERSION)
sqlc-check:
	$(SQLC) generate -f db/sqlc.yaml
	git diff --exit-code internal/db

## ── Docker ───────────────────────────────────────────────────────────────────

docker-build:
	docker build -t $(APP_NAME):dev .

prod:
	docker build -t $(APP_NAME):prod .

## ── Clean ────────────────────────────────────────────────────────────────────

clean:
	rm -rf $(BIN_DIR) tmp/ coverage.out
