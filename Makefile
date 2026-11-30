.DEFAULT_GOAL := help
BINARY := bin/meliora-sync
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.Version=$(VERSION)

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

.PHONY: run
run: ## Run with memory backends and a development secret
	SYNC_INDEX_BACKEND=memory SYNC_BODIES_BACKEND=memory \
	SYNC_TOKEN_SECRET=dev-secret go run -ldflags "$(LDFLAGS)" .

.PHONY: serve
serve: ## Run with .env loaded (D1 + R2)
	@test -f .env || { echo "copy .env.example to .env first"; exit 1; }
	set -a; . ./.env; set +a; go run -ldflags "$(LDFLAGS)" .

.PHONY: token
token: ## Print a development token (USER=… SECRET=…)
	go run ./tools/mint -user $${USER:-user-1} -secret $${SECRET:-dev-secret} -ttl $${TTL:-1h}

.PHONY: build
build: ## Build the binary into bin/
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

.PHONY: test
test: ## Run the test suite
	go test ./...

.PHONY: test-race
test-race: ## Run the test suite with the race detector
	go test -race ./...

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: fmt
fmt: ## Format the tree
	gofmt -w .

.PHONY: check
check: fmt vet test ## Format, vet and test

.PHONY: docker
docker: ## Build the container image
	docker build --build-arg VERSION=$(VERSION) -t meliora-sync:$(VERSION) .

.PHONY: schema
schema: ## Print the SQL the service applies at boot
	@go run ./tools/schema

.PHONY: clean
clean: ## Remove build output
	rm -rf bin
