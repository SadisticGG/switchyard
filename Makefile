.PHONY: run test integration cover lint build docker up down web bench

run:
	go run ./cmd/switchyard -config configs/demo.yaml

test:
	go test -race ./...

integration: # needs Docker
	go test -race -tags=integration ./internal/storage/... ./internal/limits/... ./internal/cache/... ./internal/redisbatch/...

cover:
	go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out

lint:
	golangci-lint run

build:
	CGO_ENABLED=0 go build -trimpath -o bin/switchyard ./cmd/switchyard

docker:
	docker build -t switchyard:dev .

web: # admin console checks, as in CI
	cd web && pnpm install --frozen-lockfile && pnpm lint && pnpm typecheck && pnpm test && pnpm build

bench: # needs Docker; see bench/README.md
	docker compose -f bench/docker-compose.yml up -d --build --wait
	bench/run.sh overhead
	docker compose -f bench/docker-compose.yml down

up: # gateway, console, PostgreSQL, Redis, Prometheus, Grafana, Jaeger
	docker compose up --build

down:
	docker compose down
