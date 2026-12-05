BINARY := bin/hefp

# Load local settings when a .env file exists.
ifneq (,$(wildcard .env))
include .env
export
endif

.PHONY: build run redis test cover bench vet fmt check

build: ## Build the proxy into bin/hefp
	go build -o $(BINARY) .

run: ## Run the proxy (needs Redis, see `make redis`)
	go run .

redis: ## Start a throwaway Redis for local runs
	docker run --rm -p 6379:6379 redis:7-alpine

test: ## Run all tests with the race detector
	go test -race -count=1 ./...

cover: ## Run the tests and print total statement coverage
	go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -n 1

bench: ## Benchmark a GET through the proxy, from the origin and from the cache
	go test -run '^$$' -bench . -benchmem .

vet:
	go vet ./...

fmt:
	gofmt -l -w .

check: vet test ## What CI runs
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
