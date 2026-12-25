.PHONY: frontend-check generated-check validate-deploy db-up db-down migrate-up migrate-down migrate-status templ css assets seed dev build build-linux verify-scripts restore-drill test test-integration gofmt-check staticcheck govulncheck shellcheck npm-audit lint

db-up:
	docker compose up -d

db-down:
	docker compose down

migrate-up:
	go run ./cmd/migrate up

migrate-down:
	go run ./cmd/migrate down

migrate-status:
	go run ./cmd/migrate status

templ:
	go tool templ generate

css:
	npm run build:css

assets:
	npm run build:assets

seed:
	go run ./cmd/seed

dev: templ assets
	go run ./cmd/server

# Release version stamped into binaries (healthz identity). Override with
# `make build-linux VERSION=v1.0.1`; deploy-release.sh also writes a VERSION
# file into the release dir, which the server prefers at runtime.
VERSION ?= dev
LDFLAGS := -X inpartner-lms/internal/buildinfo.Version=$(VERSION)

build: templ assets
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/server ./cmd/server
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/migrate ./cmd/migrate
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/seed ./cmd/seed
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/ops ./cmd/ops

build-linux: templ assets
	mkdir -p bin/linux-amd64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/linux-amd64/server ./cmd/server
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/linux-amd64/migrate ./cmd/migrate
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/linux-amd64/seed ./cmd/seed
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/linux-amd64/ops ./cmd/ops

verify-scripts:
	bash -n deploy/scripts/*.sh
	bash deploy/scripts/ops_guard_test.sh
	bash deploy/scripts/auto_deploy_test.sh

validate-deploy:
	bash deploy/scripts/validate-deploy.sh

restore-drill:
	./deploy/scripts/restore-drill.sh

# Unit tests only: no database needed. Integration tests skip themselves
# automatically when TEST_DATABASE_URL is unset or unsafe (internal/testdb),
# so this passes on any machine. Use test-integration to actually run them.
test:
	go test ./...

# Full suite including database integration tests, run serially (-p 1)
# because they share one test database. TEST_DATABASE_URL is mandatory and
# its database name must end in _test; the internal/testdb guard re-checks
# this in Go and skips (never writes) if the URL is unsafe. Never point
# TEST_DATABASE_URL at a database that holds real data: integration tests
# insert and delete rows.
export TEST_DATABASE_URL
test-integration:
	@if [ -z "$$TEST_DATABASE_URL" ]; then \
		echo "test-integration: TEST_DATABASE_URL belum diset." >&2; \
		echo "Contoh: TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable make test-integration" >&2; \
		echo "Nama database wajib berakhiran _test dan khusus untuk test (integration test menulis dan menghapus baris)." >&2; \
		exit 1; \
	fi
	@url="$$TEST_DATABASE_URL"; \
	case "$$url" in \
		postgres://*|postgresql://*) ;; \
		*) echo "test-integration: TEST_DATABASE_URL harus berupa URL postgres:// atau postgresql://." >&2; exit 1 ;; \
	esac; \
	case "$$url" in \
		*'?'*dbname=*|*'?'*database=*|*'&'*dbname=*|*'&'*database=*) \
			echo "test-integration: TEST_DATABASE_URL tidak boleh mengandung parameter query dbname/database yang menimpa nama database." >&2; exit 1 ;; \
	esac; \
	path="$${url%%[?#]*}"; path="$${path%/}"; db="$${path##*/}"; \
	case "$$db" in \
		*_test) ;; \
		*) echo "test-integration: nama database '$$db' pada TEST_DATABASE_URL tidak berakhiran _test; ditolak demi keamanan." >&2; exit 1 ;; \
	esac; \
	if [ "$$db" = "_test" ]; then \
		echo "test-integration: nama database pada TEST_DATABASE_URL tidak boleh hanya '_test'." >&2; exit 1; \
	fi
	go test -count=1 -p 1 ./...

# --- Lint & audit gate (CI runs these exact targets) ---
# Tool versions pinned; bump deliberately and re-run before committing.
STATICCHECK_VERSION ?= v0.8.2
GOVULNCHECK_VERSION ?= v1.11.0

gofmt-check:
	@out="$$(gofmt -l cmd internal web migrations)"; \
	if [ -n "$$out" ]; then \
		echo "gofmt-check: files not gofmt-clean:" >&2; \
		echo "$$out" >&2; \
		exit 1; \
	fi

staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

govulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

shellcheck:
	shellcheck -S warning deploy/scripts/*.sh

# Build-time CSS dependencies only (Tailwind/daisyUI/HTMX); nothing
# from node_modules ships at runtime, but a compromised build dep is
# still a supply-chain risk, so high+ findings fail the gate.
npm-audit:
	npm audit --audit-level=high

lint: gofmt-check staticcheck govulncheck shellcheck npm-audit
	go vet ./...

# JS syntax/behaviour (nav history purge, error-partial swap, focus,
# autosave serialization) + static a11y checks over templ sources.
frontend-check:
	node scripts/check-frontend.mjs

# Generated files must match their sources: templ output, built CSS,
# vendored HTMX. Run on a clean tree (CI does); any drift fails.
generated-check:
	go tool templ generate
	npm run build:assets
	git diff --stat --exit-code -- internal web/static/css/app.css web/static/js/htmx.min.js
