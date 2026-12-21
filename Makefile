# Podplane <https://podplane.dev>
# Copyright The Podplane Authors
# SPDX-License-Identifier: Apache-2.0

.DEFAULT_GOAL := help

# Go tools are pinned in tools/go.mod, so their dependencies stay out of ours.
# The path is absolute because the targets below run in each module.
GOTOOL := go tool -modfile=$(CURDIR)/tools/go.mod

# Keep in step with the github/gh-actions-lock@verify/ version in ci.yaml
GH_ACTIONS_LOCK_VERSION := v0.5.1

# Every module except tools: the core module (.) and each provider's
MODULES := $(shell find . -name go.mod -not -path './tools/*' -exec dirname {} \; | sort)

.PHONY: help setup fmt tidy lint precommit test e2e clean tag

help: ## Show available targets
	@echo "Usage: make <target>"
	@awk 'BEGIN {FS = ":.*?## "} /^##@/ {printf "\n\033[1m%s\033[0m\n", substr($$0, 5)} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-13s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

setup: ## Install pinned tools and git hooks
	@command -v go >/dev/null 2>&1 || { echo "go is required but not installed"; exit 1; }
	@command -v mise >/dev/null 2>&1 || { echo "mise is required but not installed (https://mise.jdx.dev)"; exit 1; }
	@mise install
	@mise exec -- gh actions-lock --version 2>/dev/null | grep -qx 'actions-lock version $(GH_ACTIONS_LOCK_VERSION)' || { \
		mise exec -- gh extension remove actions-lock >/dev/null 2>&1 || true; \
		mise exec -- gh extension install github/gh-actions-lock --pin $(GH_ACTIONS_LOCK_VERSION); \
	}
	@$(GOTOOL) golangci-lint version
	@ln -sf ../../scripts/git-hooks/pre-commit .git/hooks/pre-commit
	@ln -sf ../../scripts/git-hooks/commit-msg .git/hooks/commit-msg
	@ln -sf ../../scripts/git-hooks/pre-push .git/hooks/pre-push
	@echo "Tools and git hooks installed."

##@ Build & Test

fmt: ## Format Go source files
	@gofmt -w .

tidy: ## Run go mod tidy in every module
	@set -e; for m in $(MODULES) tools; do (cd $$m && go mod tidy); done

lint: ## Run golangci-lint, shellcheck, actionlint and zizmor
	@set -e; for m in $(MODULES); do echo "golangci-lint $$m"; (cd $$m && $(GOTOOL) golangci-lint run); done
	@mise exec -- shellcheck scripts/release scripts/git-hooks/*
	@mise exec -- $(GOTOOL) actionlint
	@# -qq hides zizmor's notes on offline mode and lockfile support. Strict
	@# collection fails on files it can't parse rather than warning.
	@mise exec -- zizmor -qq --strict-collection .github

precommit: ## Check formatting, go.mod files, the actions lockfile and lint (read-only)
	@UNFORMATTED=$$(gofmt -l .); \
	if [ -n "$$UNFORMATTED" ]; then \
		echo "The following files need formatting (run 'make fmt'):"; \
		echo "$$UNFORMATTED"; \
		exit 1; \
	fi
	@set -e; for m in $(MODULES) tools; do (cd $$m && go mod tidy -diff); done
	@mise exec -- gh actions-lock --verify-local >/dev/null
	@$(MAKE) --no-print-directory lint

test: ## Run unit tests with the race detector
	@set -e; for m in $(MODULES); do (cd $$m && go test -race ./...); done

e2e: ## Run all tests, including against SeaweedFS, OpenBao and Floci (needs Docker or Podman)
	@set -e; for m in $(MODULES); do (cd $$m && ADAPTERS_E2E=1 mise exec -- go test -race -count=1 ./...); done

clean: ## Remove generated local files
	@find . -name 'coverage*.out' -delete

##@ Release

tag: ## Bump, then tag, every module at VERSION (usage: make tag VERSION=v0.2.0)
	@if [ -z "$(VERSION)" ]; then echo "ERROR: VERSION is required. Usage: make tag VERSION=v0.2.0"; exit 1; fi
	@scripts/release tag "$(VERSION)"
