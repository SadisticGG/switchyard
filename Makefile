.PHONY: run test cover lint build docker

run:
	go run ./cmd/switchyard -config configs/demo.yaml

test:
	go test -race ./...

cover:
	go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out

lint:
	golangci-lint run

build:
	CGO_ENABLED=0 go build -trimpath -o bin/switchyard ./cmd/switchyard

docker:
	docker build -t switchyard:dev .
