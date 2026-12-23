# Developer tasks. Run "make" for the list.

GO ?= go
FUZZTIME ?= 20s

.DEFAULT_GOAL := help

.PHONY: help
help: ## List the tasks
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build the binary
	$(GO) build -trimpath -o oauthproxy .

.PHONY: test
test: ## Run the tests under the race detector
	$(GO) test -race -coverpkg=./... -coverprofile=coverage.out ./...
	@$(GO) tool cover -func=coverage.out | tail -1

.PHONY: lint
lint: ## Run the linters
	$(GO) mod tidy -diff
	golangci-lint run

.PHONY: fmt
fmt: ## Format the code
	golangci-lint fmt

.PHONY: vuln
vuln: ## Scan for known vulnerabilities
	$(GO) run golang.org/x/vuln/cmd/govulncheck@latest ./...

.PHONY: fuzz
fuzz: ## Run each fuzz target for FUZZTIME
	$(GO) test -run '^$$' -fuzz '^FuzzServeHTTP$$' -fuzztime $(FUZZTIME) ./internal/proxy
	$(GO) test -run '^$$' -fuzz '^FuzzTokenLifetime$$' -fuzztime $(FUZZTIME) ./internal/proxy
	$(GO) test -run '^$$' -fuzz '^FuzzParseConfig$$' -fuzztime $(FUZZTIME) ./internal/cli

.PHONY: check
check: lint test vuln ## Everything CI checks

.PHONY: snapshot
snapshot: ## Build a full release locally without publishing it
	goreleaser release --snapshot --clean
