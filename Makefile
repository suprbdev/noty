# Binary name defaults to the directory (= repo) name; override with NAME=.
NAME    ?= $(notdir $(CURDIR))
# Path to the main package. Use ./cmd/$(NAME) if you keep a cmd/ layout.
MAIN    ?= .
GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: help build test lint release

.DEFAULT_GOAL := help

help: ## Show this help
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-16s\033[0m %s\n", $$1, $$2}'

build: ## Build the binary into bin/
	$(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/$(NAME) $(MAIN)

test: ## Run tests with the race detector
	$(GO) test -race ./...

lint: ## Run golangci-lint (falls back to go vet when not installed)
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run ./...; else echo "golangci-lint not found; running go vet"; $(GO) vet ./...; fi

# Verifies, tags, and pushes; the Release workflow (release.yaml) then builds
# the binaries and publishes the GitHub release with generated notes.
release: ## Cut a new release (prompts for version, tags, pushes)
	@set -e; \
	git diff --quiet && git diff --cached --quiet || { echo "error: working tree dirty — commit or stash first"; exit 1; }; \
	current=$$(git describe --tags --abbrev=0 2>/dev/null || echo "(none)"); \
	echo "Current version: $$current"; \
	printf "New version (vX.Y.Z): "; read -r version; \
	echo "$$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$$' || { echo "error: invalid version '$$version' (expected vX.Y.Z)"; exit 1; }; \
	if git rev-parse -q --verify "refs/tags/$$version" >/dev/null; then echo "error: tag $$version already exists"; exit 1; fi; \
	$(MAKE) test lint; \
	git tag -a "$$version" -m "$$version"; \
	git push origin HEAD "$$version"; \
	url=$$(git remote get-url origin | sed -E 's#^git@github\.com:#https://github.com/#; s#\.git$$##'); \
	echo "Pushed $$version — the Release workflow is publishing it:"; \
	echo "  $$url/actions/workflows/release.yaml"
