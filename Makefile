# AI-API. "make help" lists the targets.

.PHONY: help run build test vet docker-up docker-down docker-logs

help:
	@grep -E '^[a-z-]+:.*## ' Makefile | sed -e 's/:.*## /\t/'

run: build ## AI-API on :8081 with .env (AIAPI_MODE: mock, live, live-write)
	./bin/ai-api

build: ## binary into bin/
	go build -o bin/ai-api ./cmd/ai-api

test: ## tests with the race detector
	go test -race ./...

vet: ## gofmt check and go vet
	gofmt -l cmd internal
	go vet ./...

docker-up: ## build and start the container (docker compose up -d --build)
	docker compose up -d --build

docker-down: ## stop and remove the container
	docker compose down

docker-logs: ## follow the container log
	docker compose logs -f
