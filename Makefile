.PHONY: run test integration cover lint build docker up down

run:
	go run ./cmd/switchyard -config configs/demo.yaml

test:
	go test -race ./...

integration: # needs Docker
	go test -race -tags=integration ./internal/storage/... ./internal/limits/...

cover:
	go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out

lint:
	golangci-lint run

build:
	CGO_ENABLED=0 go build -trimpath -o bin/switchyard ./cmd/switchyard

docker:
	docker build -t switchyard:dev .

up: # gateway + PostgreSQL + Redis
	docker compose up --build

down:
	docker compose down
