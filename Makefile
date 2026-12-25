REV := $(shell git describe --tags --always --dirty 2>/dev/null || echo unknown)
GORELEASER_VERSION := v2.18.2
ACTIONLINT_VERSION := v1.7.12
GOVULNCHECK_VERSION := v1.9.0
GOLANGCI_LINT_VERSION := v2.14.0
GORELEASER := go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)
GOLANGCI_LINT := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: build test lint lint-all vet fmt generate release-check release-snapshot release-test actionlint shellcheck vulncheck adapters-lock

build:
	go build -tags forceposix -ldflags "-X main.revision=$(REV) -s -w" -o .bin/desklet ./cmd/desklet

test:
	go test -race -count=1 -timeout 25m -tags forceposix ./...

lint:
	$(GOLANGCI_LINT) run

lint-all:
	GOBIN=$(CURDIR)/.bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	for goos in linux darwin windows; do GOOS=$$goos .bin/golangci-lint run || exit 1; done

vet:
	for goos in linux windows; do GOOS=$$goos go vet -tags forceposix ./... || exit 1; done

fmt:
	$(GOLANGCI_LINT) fmt ./...

generate:
	go generate ./...

release-check:
	$(GORELEASER) check

release-snapshot:
	$(GORELEASER) release --snapshot --clean --skip=sign

release-test: release-snapshot
	go test -tags release -count=1 -run '_Snapshot$$' .

actionlint:
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

shellcheck:
	shellcheck install.sh .github/actions/bubblewrap/setup.sh

vulncheck:
	GOBIN=$(CURDIR)/.bin go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	for goos in linux darwin windows; do GOOS=$$goos .bin/govulncheck -tags forceposix ./... || exit 1; done

adapters-lock:
	for d in internal/runtimes/adapters/*/; do (cd "$$d" && rm -f package-lock.json && npm install --package-lock-only --ignore-scripts --no-audit --no-fund --registry=https://registry.npmjs.org/) || exit 1; done
