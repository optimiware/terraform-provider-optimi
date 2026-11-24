SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

BINARY := terraform-provider-optimi
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
DIST_DIR ?= dist
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: help generate docs fmt-check vet test testacc build install tofu-check check clean

help:
	@echo "generate    Regenerate Go API client from api/openapi.yaml"
	@echo "docs        Generate and validate Terraform Registry docs under docs/"
	@echo "fmt-check   Verify Go files are formatted with gofmt"
	@echo "vet         Run go vet across all packages"
	@echo "test        Run unit tests with the race detector"
	@echo "testacc     Run acceptance tests (requires TF_ACC=1 and live/QA Platform credentials)"
	@echo "build       Build $(DIST_DIR)/$(BINARY) for the local platform"
	@echo "install     Install $(BINARY) into GOBIN / GOPATH/bin"
	@echo "tofu-check  Check OpenTofu formatting in examples/"
	@echo "check       Run all local verification gates (fmt-check, vet, test, build, tofu-check)"
	@echo "clean       Remove build artifacts"

generate:
	go generate ./...

docs:
	go tool tfplugindocs generate --provider-name optimi --rendered-provider-name "Optimi"
	go tool tfplugindocs validate --provider-name optimi

fmt-check:
	@unformatted="$$(gofmt -l .)"; \
	if [[ -n "$$unformatted" ]]; then \
		echo "Unformatted Go files:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

vet:
	go vet ./...

test:
	go test -race -count=1 ./...

testacc:
	TF_ACC=1 go test -v -race -count=1 -timeout 20m ./...

build:
	@mkdir -p "$(DIST_DIR)"
	go build -trimpath -ldflags "$(LDFLAGS)" -o "$(DIST_DIR)/$(BINARY)" .

install:
	go install -trimpath -ldflags "$(LDFLAGS)" .

tofu-check:
	@if command -v tofu >/dev/null 2>&1; then \
		if compgen -G "examples/*/*.tf" >/dev/null || compgen -G "examples/*/*/*.tf" >/dev/null; then \
			tofu fmt -check -recursive examples/; \
		fi; \
	else \
		echo "tofu not installed; skipped examples formatting check."; \
	fi

check: fmt-check vet test build tofu-check

clean:
	rm -rf "$(DIST_DIR)" coverage.out
