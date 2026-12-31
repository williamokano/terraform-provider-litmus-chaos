COMPOSE := docker compose -f dev/compose.yaml

.DEFAULT_GOAL := test

.PHONY: build
build: ## Build the provider
	go build ./...

.PHONY: generate
generate: ## Format the examples and regenerate docs/
	go generate ./...

.PHONY: lint
lint: ## Run the linters
	golangci-lint run

.PHONY: test
test: ## Run the unit tests
	go test -race ./...

.PHONY: up
up: ## Start a local Litmus on http://localhost:1337
	$(COMPOSE) up -d --wait

.PHONY: down
down: ## Stop the local Litmus and delete its data
	$(COMPOSE) down -v

.PHONY: testacc
testacc: ## Run every test, including those that need Litmus and Terraform
	TF_ACC=1 go test ./... -v -count=1 $(TESTARGS) -timeout 15m
