.PHONY: db-up db-down migrate-up migrate-down migrate-status templ css assets seed dev build build-linux verify-scripts restore-drill test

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

build: templ assets
	CGO_ENABLED=0 go build -o bin/server ./cmd/server
	CGO_ENABLED=0 go build -o bin/migrate ./cmd/migrate
	CGO_ENABLED=0 go build -o bin/seed ./cmd/seed

build-linux: templ assets
	mkdir -p bin/linux-amd64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/linux-amd64/server ./cmd/server
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/linux-amd64/migrate ./cmd/migrate
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/linux-amd64/seed ./cmd/seed

verify-scripts:
	bash -n deploy/scripts/*.sh

restore-drill:
	./deploy/scripts/restore-drill.sh

test:
	go test -v ./...
