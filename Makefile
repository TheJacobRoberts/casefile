.DEFAULT_GOAL := help
.PHONY: help up down generate generate-check lint test verify

help: ## List targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-16s %s\n", $$1, $$2}'

up: ## Start Redpanda and ingest with Docker Compose
	docker compose up --build --detach --wait

down: ## Stop the Compose stack and remove its volumes
	docker compose down --volumes --remove-orphans

generate: ## Regenerate protobuf code with buf
	go tool -modfile=go.tool.mod buf format --write
	go tool -modfile=go.tool.mod buf generate

generate-check: ## Fail if protobuf code is stale or the proto files are not formatted
	bash scripts/generate-check.sh

lint: ## Run golangci-lint
	go tool -modfile=go.tool.mod golangci-lint run ./...

test: ## Run all Go tests, including testcontainers integration tests (needs Docker)
	go test -race -count=1 ./...

verify: generate-check lint test ## generate-check + lint + test
