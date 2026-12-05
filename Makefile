GOLANGCI_LINT_VERSION := v2.15.0
GOLANGCI_LINT := $(CURDIR)/bin/golangci-lint

.PHONY: test lint lint-selftest guard-selftest phase0-gate
.PHONY: test-oracle test-integration gate-p1-cloud gate-p1-mac gate-p1a
.PHONY: gate-config gate-schema gate-http gate-http-hs gate-spec gate-sdk gate-auth gate-db gate-hygiene

ORACLE_N ?= 100000
ORACLE_PKGS ?= pyfmt pyjson pyre pyiso tokenizer tags graphview
P1_PROFILE ?= p1-ref
P1_SEED ?= testdata/seed/p1.dump
HTTP_CORPUS ?= testdata/http/*.jsonl
HTTP_OUT ?= runs/httpdiff
SDK_FLAGS ?=
TENANT_EXTENSION := hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension
# the key testdata/http/auth.jsonl sends
TENANT_API_KEY := hs-test-key
HSPAIR = go run ./cmd/hsrun pair --profile $(P1_PROFILE) $(if $(P1_SEED),--seed $(P1_SEED)) --

test:
	go test ./...

test-oracle:
	go test -tags oracle -count=1 -v $(foreach p,$(ORACLE_PKGS),./internal/$(p)/...) -oracle.n=$(ORACLE_N)

test-integration:
	go test -tags integration -count=1 ./...

# Phase-1 gates (plan phase-1 §5). G1.4 is MAC-ONLY; everything else is CLOUD-OK.
gate-p1-cloud: test-oracle gate-config gate-schema gate-http gate-spec gate-http-hs gate-sdk gate-auth gate-db gate-hygiene

gate-p1-mac:
	scripts/gate/familyclaw-copy.sh

gate-p1a:
	$(MAKE) test-oracle ORACLE_PKGS="pyfmt pyjson pyiso"
	$(MAKE) gate-config gate-schema
	$(MAKE) gate-http gate-spec gate-http-hs P1_SEED= HTTP_CORPUS="$(foreach c,monitoring banks banks2 operations flagoff hermes,testdata/http/$(c).jsonl)"
	$(MAKE) gate-sdk SDK_FLAGS=--direct
	$(MAKE) gate-auth

gate-config:
	go test -tags 'oracle integration' -count=1 ./internal/config/... ./internal/configresolver/...

gate-schema:
	go run ./tools/schemagate -matrix full

.PHONY: schema-snapshot
schema-snapshot:
	go run ./tools/schemasnap

comma := ,
space := $(subst ,, )

# one httpdiff run over every corpus: gate-spec reads its observations
gate-http:
	$(HSPAIR) go run ./tools/httpdiff -corpus '$(subst $(space),$(comma),$(strip $(HTTP_CORPUS)))' -out $(HTTP_OUT)

gate-spec:
	go run ./tools/specdiff -spec testdata/openapi/served.json -routes docs/routes.tsv -observed $(HTTP_OUT)/

# G1.5 under BASE_PATH=/hs: docs, OpenAPI and a few routes byte for byte
gate-http-hs:
	go run ./cmd/hsrun pair --profile $(P1_PROFILE) --set HINDSIGHT_API_BASE_PATH=/hs -- \
		go run ./tools/httpdiff -base-path /hs -corpus testdata/http/openapi.jsonl -out $(HTTP_OUT)/hs
	go run ./tools/specdiff -spec testdata/openapi/served-hs.json -routes docs/routes.tsv -observed $(HTTP_OUT)/hs/

gate-sdk:
	scripts/gate/sdk-p1.sh $(SDK_FLAGS)

gate-auth:
	go test -count=1 ./internal/httpapi/admission/... ./internal/auth/...
	go test -count=1 ./internal/httpapi/handlers -run '^TestAuthOrder$$'
	go run ./cmd/hsrun pair --profile $(P1_PROFILE) --set HINDSIGHT_API_TENANT_EXTENSION=$(TENANT_EXTENSION) \
		--set HINDSIGHT_API_TENANT_API_KEY=$(TENANT_API_KEY) -- go run ./tools/httpdiff -corpus testdata/http/auth.jsonl -out $(HTTP_OUT)/auth

gate-db:
	go test -tags integration -count=1 ./internal/... -run 'TestScenarioVsPython|TestCascadePrimitivesVsPython'

gate-hygiene: lint test
	go run ./tools/devcheck
	go run ./tools/funcscan --check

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
