GOLANGCI_LINT_VERSION := v2.15.0
GOLANGCI_LINT := $(CURDIR)/bin/golangci-lint

.PHONY: test lint lint-selftest guard-selftest phase0-gate

test:
	go test ./...

lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run ./...

lint-selftest: $(GOLANGCI_LINT)
	GOLANGCI_LINT=$(GOLANGCI_LINT) scripts/harness/lint-selftest.sh

guard-selftest:
	scripts/harness/guard-private.sh --self-test

phase0-gate:
	scripts/harness/phase0-gate.sh --twice $(GATE_FLAGS)

# Built with the module's toolchain so the linter understands its Go version.
$(GOLANGCI_LINT): Makefile
	GOBIN=$(CURDIR)/bin GOTOOLCHAIN=$$(go env GOVERSION) \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	@touch $@
