.PHONY: swagger docs-llms assistant-eval evals evals-final evals-summary evals-compare evals-dry build run test test-part test-sandbox-container clean dev release docker-build quickstart-file openlineage-it e2e e2e-plugins e2e-stack-up e2e-stack-down load profile dev-deps generate-operator lint server-lint frontend-build actionlint frontend-lint frontend-typecheck fix \
	verify verify-go verify-web verify-swagger verify-plugin verify-agent-files verify-rule-ids verify-prose install-hooks agent-setup \
	sdk sdk-generate sdk-test sdk-build sdk-lint sdk-clean \
	sdk-go sdk-go-generate sdk-go-lint sdk-go-test sdk-go-build sdk-go-clean \
	sdk-py sdk-py-deps sdk-py-install sdk-py-generate sdk-py-lint sdk-py-test sdk-py-build sdk-py-clean \
	sdk-ts sdk-ts-deps sdk-ts-install sdk-ts-generate sdk-ts-lint sdk-ts-test sdk-ts-build sdk-ts-clean

# Build variables
BINARY_NAME=marmot
GO_FILES=$(shell find . -name '*.go')
VERSION ?= $(shell git describe --tags --always --dirty --match=v* 2> /dev/null || echo "v0.0.0")
LDFLAGS_VERSION=-X "github.com/marmotdata/marmot/internal/cmd.Version=$(VERSION)"

SWAG_VERSION := v1.16.6
GO_SWAGGER_VERSION := v0.37.0
ACTIONLINT_VERSION := v1.7.12
UV_VERSION := 0.14
SWAG := $(shell go env GOPATH)/bin/swag

$(SWAG):
	go install github.com/swaggo/swag/cmd/swag@$(SWAG_VERSION)

GO_SWAGGER := $(shell go env GOPATH)/bin/swagger

$(GO_SWAGGER):
	go install github.com/go-swagger/go-swagger/cmd/swagger@$(GO_SWAGGER_VERSION)

swagger: $(SWAG)
	$(SWAG) init -d internal/api --generalInfo v1/server.go --parseDependency --output docs
	go run ./internal/core/assistant/gen
	rm -f $(SDK_OPENAPI3)

# The docs bundled into the server for the assistant, rebuilt from web/docs. Run it after committing a docs change; it needs pnpm and the network, so make verify does not check it.
docs-llms:
	internal/core/marmotdocs/refresh.sh

build:
	go build -ldflags '-s -w' -o bin/$(BINARY_NAME) cmd/main.go

dev: swagger
	go build -ldflags '-s -w' -tags=swagger -o bin/$(BINARY_NAME) cmd/main.go
	MARMOT_LOGGING_LEVEL=debug MARMOT_SERVER_ALLOW_UNENCRYPTED=true MARMOT_TELEMETRY_ENABLED=false ./bin/$(BINARY_NAME) run

frontend-build:
	cd web/marmot && pnpm install && node scripts/generate-icon-bundle.mjs && pnpm build
	rm -rf internal/staticfiles/build
	mkdir -p internal/staticfiles/build
	cp -r web/marmot/build/* internal/staticfiles/build/

release: clean swagger frontend-build
	go build -tags=production -ldflags '-s -w $(LDFLAGS_VERSION)' -o bin/$(BINARY_NAME) cmd/main.go
	rm -rf internal/staticfiles/build

test:
	go test -v ./...

# One of PARTS even parts of the Go tests, for machines that run them side by side.
test-part:
	@test -n "$(PART)" && test -n "$(PARTS)" || { echo "Set PART and PARTS, such as PART=1 PARTS=4"; exit 1; }
	go test -p 2 -timeout 30m $$(go list ./... | awk 'NR % $(PARTS) == $(PART) % $(PARTS)')

# The plugin sandbox's adversarial tests at the level a container gives: no capabilities, an unprivileged user and
# Docker's default seccomp profile, where user namespaces are not available. On the host, go test runs the same
# tests at every level the machine has; MARMOT_SANDBOX_REQUIRE makes a missing level a failure, not a skip.
SANDBOX_TEST_IMAGE ?= debian:stable-slim@sha256:cca278b81870b7181a348383880667206bd348c46de2d4aca3db9eb0ca94f873
SANDBOX_TEST_DIR := bin/sandbox-test
test-sandbox-container:
	mkdir -p $(SANDBOX_TEST_DIR)
	CGO_ENABLED=0 GOWORK=off go test -c -o $(SANDBOX_TEST_DIR)/sandbox.test ./internal/plugin/sandbox/
	CGO_ENABLED=0 GOWORK=off go build -o $(SANDBOX_TEST_DIR)/hostile ./internal/plugin/testdata/hostile
	CGO_ENABLED=1 GOWORK=off go build -o $(SANDBOX_TEST_DIR)/hostile-cgo ./internal/plugin/testdata/hostile
	CGO_ENABLED=0 GOWORK=off go build -tags hostile_manifest -o $(SANDBOX_TEST_DIR)/hostile-identity ./internal/plugin/testdata/hostile
	docker run --rm --cap-drop ALL --user 65534:65534 -v "$(CURDIR)/$(SANDBOX_TEST_DIR):/work:ro" \
		-e MARMOT_SANDBOX_FIXTURES=/work -e MARMOT_SANDBOX_REQUIRE=restricted \
		$(SANDBOX_TEST_IMAGE) /work/sandbox.test -test.v -test.count=1

# assistant-eval asks a real model the assistant's eval questions about a running, seeded Marmot, which answers its tools as the product does only when built with -tags evalstack, as the stack of make evals is. See internal/core/assistant/evals/eval_test.go for the settings.
assistant-eval:
	@if [ -z "$(MODEL)" ]; then echo "Set MODEL, such as make assistant-eval MODEL=gpt-oss-32k:latest"; exit 1; fi
	MARMOT_EVAL_MODEL=$(MODEL) GOWORK=off go test -tags eval -run TestAssistantEval -count=1 -timeout 4h -v ./internal/core/assistant/evals/

# evals asks one model the chat and agent cases on a stack of its own, and prints a table. It needs Docker. A model that may cost money needs its prices in dollars for a million tokens and a limit for the whole run, such as
#   make evals MODEL=claude-haiku-5-5 PRICE_INPUT=0.10 PRICE_OUTPUT=0.50 MAX_USD=1.50
# with its key in MARMOT_EVAL_API_KEY. SET is tuning, holdout or all. The rest is optional: SUITE=chat or agents, GROUP, CASES (ids, or @internal/evals/core.txt), RUNS, STYLES=1 for the cases that are also asked in messy writing, OUT, STACK for one that is up and KEEP=1 to leave its own up. See internal/evals/cmd/evalrun.
SET ?= tuning
OUT ?= evals-out/$(subst :,-,$(subst /,-,$(MODEL)))-$(shell date -u +%Y%m%d-%H%M%S)
evals: export GOWORK = off
evals:
	@if [ -z "$(MODEL)" ]; then echo "Set MODEL, such as make evals MODEL=gpt-oss-32k:latest"; exit 1; fi
	@MARMOT_EVAL_MODEL="$(MODEL)" MARMOT_EVAL_SET="$(SET)" \
	$(if $(GROUP),MARMOT_EVAL_GROUPS="$(GROUP)") $(if $(CASES),MARMOT_EVAL_CASES="$(CASES)") $(if $(RUNS),MARMOT_EVAL_RUNS="$(RUNS)") $(if $(STYLES),MARMOT_EVAL_STYLES="$(STYLES)") \
	$(if $(PRICE_INPUT),MARMOT_EVAL_PRICE_INPUT="$(PRICE_INPUT)") $(if $(PRICE_OUTPUT),MARMOT_EVAL_PRICE_OUTPUT="$(PRICE_OUTPUT)") $(if $(MAX_USD),MARMOT_EVAL_MAX_USD="$(MAX_USD)") \
	go run ./internal/evals/cmd/evalrun -out "$(OUT)" $(if $(STACK),-stack "$(STACK)") $(if $(SUITE),-suites "$(SUITE)") $(if $(KEEP),-keep)

# evals-final asks every model of a file everything, clean and in messy writing, ROUNDS times over, for at most MAX_USD dollars in all, and prints one table:
#   make evals-final MODELS=models.txt MAX_USD=20
# A line of the file is a model, its prices for a million tokens and the variable its key is in, such as
#   claude-haiku-5-5 input=0.10 output=0.50 cache_read=0.01 cache_write=0.125 key=ANTHROPIC_API_KEY
# url, protocol and context are optional. A model with a url and no key is sent none. After a stop, the same command carries on in OUT and counts what was spent there.
evals-final: OUT = evals-out/final
evals-final: SET = all
evals-final:
	@if [ -z "$(MODELS)" ] || [ -z "$(MAX_USD)" ]; then echo "Set MODELS, a file of models, and MAX_USD, the most that all of it may cost"; exit 1; fi
	@MARMOT_EVAL_SET="$(SET)" MARMOT_EVAL_MAX_USD="$(MAX_USD)" GOWORK=off go run ./internal/evals/cmd/evalrun -final "$(MODELS)" -out "$(OUT)" -rounds "$(or $(ROUNDS),3)" $(if $(SUITE),-suites "$(SUITE)")

# evals-summary prints one table over any number of directories of results, and evals-compare what a change did to each model, from A before it to B after it.
evals-summary:
	@GOWORK=off go run ./internal/evals/cmd/evalreport summary $(DIR)

evals-compare:
	@GOWORK=off go run ./internal/evals/cmd/evalreport compare $(if $(AIM),-aim "$(AIM)") -a "$(A)" -b "$(B)"

# evals-dry answers every case right and wrong by script, to check the cases and their checks. It asks no model.
evals-dry:
	@if [ -z "$$MARMOT_TEST_POSTGRES_DSN" ]; then echo "MARMOT_TEST_POSTGRES_DSN is not set. See AGENTS.md."; exit 1; fi
	GOWORK=off go test ./internal/core/assistant/evals -run 'TestEveryAgentCase|TestARightAnswer' -count=1

# Every check a change must pass before it is handed back. GOWORK=off matches CI, which has no go.work.
# Use make -k verify to see every failing check rather than only the first.
verify: verify-go verify-web verify-swagger verify-agent-files verify-rule-ids verify-prose
	@echo "verify: all checks passed"

verify-go:
	@if [ -z "$$MARMOT_TEST_POSTGRES_DSN" ]; then \
		echo "MARMOT_TEST_POSTGRES_DSN is not set, so database tests would skip. See AGENTS.md."; \
		exit 1; \
	fi
	GOWORK=off go build ./...
	GOWORK=off go vet ./...
	GOWORK=off go vet -tags eval ./internal/core/assistant/evals ./internal/core/tasks
	GOWORK=off $(MAKE) server-lint
	GOWORK=off go test -timeout 20m ./...
	GOWORK=off go test -tags evalstack ./internal/api/v1/mcp

verify-web: frontend-typecheck frontend-lint frontend-i18n-check

# Fails when the checked-in swagger in docs/ differs from what the annotations generate.
# Compares a fresh generation with docs/ as it is in the working tree, so an uncommitted but current docs/ passes.
verify-swagger:
	@tmp=$$(mktemp -d) && cp -r docs "$$tmp/before" && $(MAKE) --no-print-directory swagger >/dev/null && \
	  if diff -r -q -x .openapi3.yaml "$$tmp/before" docs; then rm -rf "$$tmp"; else rm -rf "$$tmp"; echo "docs/ is out of date: run make swagger"; exit 1; fi

# Agent-maintained files hold nothing personal, skills and reviewers are laid out as RULES.md says (R-AGENT-1 to R-AGENT-5).
verify-agent-files:
	scripts/check-agent-files.sh

# Every rule id is well formed and unique, and every id cited in the repository exists in RULES.md (R-AGENT-6).
verify-rule-ids:
	scripts/check-rule-ids.sh

# Prose lint (R-WRITE-*) with a pinned Vale over user docs, the UI message catalog, plugin READMEs, agent guidance and the text tools/vale/extract copies out of plugins, CLI help, MCP tools and the docs site's pages: the rule cases in tools/vale/fixtures first, then the files, then the structural docs checks (R-DOC-7, R-DOC-9). Errors fail; make verify-prose VALE_LEVEL=warning also lists the heuristic warnings.
VALE_VERSION := 3.32.0
VALE ?= bin/tools/vale-$(VALE_VERSION)
VALE_LEVEL ?= error
VALE_CONFIG := tools/vale/vale.ini
PROSE_PATHS = web/docs/docs web/marmot/messages/en.json $(wildcard plugins/*/README.md) \
	$(wildcard AGENTS.md RULES.md CLAUDE.md CONTRIBUTING.md */AGENTS.md */CLAUDE.md .agents/skills)

bin/tools/vale-$(VALE_VERSION):
	scripts/install-vale.sh $(VALE_VERSION) bin/tools

verify-prose: $(VALE)
	$(VALE) --config=$(VALE_CONFIG) test --coverage tools/vale/fixtures
	go run ./tools/vale/extract bin/prose
	$(VALE) --config=$(VALE_CONFIG) --minAlertLevel=$(VALE_LEVEL) $(PROSE_PATHS) bin/prose
	scripts/check-docs.sh

# Opt-in pre-commit hook (gofmt and the agent-file check on staged files). Undo with git config --unset core.hooksPath.
install-hooks:
	git config core.hooksPath scripts/githooks
	@echo "pre-commit hook installed from scripts/githooks"

# Claude Code reads project skills only from .claude/skills, so link it to .agents/skills locally; the link is gitignored.
agent-setup:
	@mkdir -p .claude
	@if [ -e .claude/skills ] && [ ! -L .claude/skills ]; then echo ".claude/skills exists and is not a link; remove it first"; exit 1; fi
	ln -sfn ../.agents/skills .claude/skills
	@echo "linked .claude/skills to .agents/skills"

# Build, vet and test one plugin as CI does, such as make verify-plugin P=kafka.
verify-plugin:
	@if [ -z "$(P)" ] || [ ! -f plugins/$(P)/go.mod ]; then echo "Set P to a plugin directory under plugins/, such as make verify-plugin P=kafka"; exit 1; fi
	cd plugins/$(P) && GOWORK=off go build ./... && GOWORK=off go vet ./... && GOWORK=off go test ./...
	GOWORK=off go test ./internal/plugin/install -run TestDeclarations
	MARMOT_TEST_PLUGINS=$(P) GOWORK=off go test -count=1 ./internal/plugin/install -run TestToolsAnswerEveryOrigin
	MARMOT_TEST_PLUGINS=$(P) GOWORK=off go test -count=1 ./internal/core/runs -run TestWhatIsRestrictedLater
	@if [ -z "$$MARMOT_TEST_POSTGRES_DSN" ] && [ -f plugins/$(P)/$(P)/restricted_later_test.go ]; then echo "SKIPPED: that what is restricted later leaves the catalog. The check needs MARMOT_TEST_POSTGRES_DSN; see AGENTS.md"; fi

# End-to-end suite (test/e2e): a throwaway Marmot built from this checkout, core journeys and plugin tests against real services, emulators and fakes. Run by hand before a release; never a PR check.
E2E_RUN = cd test/e2e && GOWORK=off go run ./cmd/e2e

e2e: ## Release gate: core journeys, gate suites and every gate plugin, then the k6 load smoke (error-rate ceiling; latency is reported, not gated)
	$(E2E_RUN) -mode gate
	test/load/run.sh smoke

e2e-plugins: ## Plugin tests only, such as make e2e-plugins GROUP=rdbms or PLUGIN=postgresql
	$(E2E_RUN) -mode periodic $(if $(GROUP),-group $(GROUP)) $(if $(PLUGIN),-plugin $(PLUGIN)) -core=false

e2e-stack-up: ## Start the e2e stack and leave it running; E2E_PLUGINS=a,b builds those plugins into it
	test/e2e/stack/stack.sh up

e2e-stack-down:
	test/e2e/stack/stack.sh down

# Load and profiling (test/load): k6 scenarios against a throwaway Marmot seeded with a synthetic catalog. Needs k6. Run by hand; never a PR check.
load: ## Load smoke: fresh stack, seed scale S, k6 smoke profile with an error-rate ceiling
	test/load/run.sh smoke

profile: ## Profiling run: fresh stack, seed scale M, an A/A pair, then every scenario with pprof and Postgres statistics per phase into test/load/.results/<time>/
	test/load/run.sh profile

# The quick-start Compose file as a release carries it, in bin/compose.yaml: every Marmot image in it is that release's, so the file a person fetched keeps running the version it came with.
quickstart-file:
	@mkdir -p bin
	sed 's|\(ghcr.io/marmotdata/marmot\):latest$$|\1:$(VERSION:v%=%)|' deploy/quickstart/compose.yaml > bin/compose.yaml
	@! grep -nE 'marmotdata/marmot:(latest)?$$' bin/compose.yaml
	sed -e '/^@compose.yaml@$$/{' -e 'r bin/compose.yaml' -e 'd' -e '}' deploy/quickstart/up.sh > bin/up.sh

clean:
	rm -rf bin/ internal/static/build/
	go clean

CONTROLLER_GEN ?= $$(go env GOPATH)/bin/controller-gen

generate-operator:
	$(CONTROLLER_GEN) object paths=./internal/operator/api/...
	$(CONTROLLER_GEN) crd paths=./internal/operator/api/... output:crd:dir=charts/marmot/crds

lint: frontend-lint sdk-go-lint sdk-py-lint server-lint

server-lint:
	$$(go env GOPATH)/bin/golangci-lint run --config=./.github/.golangci.yaml ./... -v

frontend-lint:
	cd web/marmot && pnpm install && pnpm run lint

# The icon bundle is generated and untracked, so a fresh checkout needs it before the type check.
frontend-typecheck:
	cd web/marmot && pnpm install && node scripts/generate-icon-bundle.mjs && pnpm run check

frontend-i18n-check:
	cd web/marmot && pnpm install && pnpm run i18n:check

fix:
	cd web/marmot && pnpm run format

actionlint:
	actionlint

openlineage-it: ## Run real OpenLineage producers (duck_lineage, dbt-ol, Spark) against a throwaway Marmot: the e2e suites openlineage and openlineage-spark
	$(E2E_RUN) -suite openlineage,openlineage-spark

docker-build:
	docker build -t marmot -f deployments/docker/Dockerfile.backend .

dev-deps:
	curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/4142a21e995c290ebc506d2009f7d12be660f01d/install.sh | sh -s -- -b $$(go env GOPATH)/bin v2.16.0
	go install github.com/swaggo/swag/cmd/swag@$(SWAG_VERSION)
	go install github.com/go-swagger/go-swagger/cmd/swagger@$(GO_SWAGGER_VERSION)
	go install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

sdk: sdk-generate
sdk-generate: sdk-go-generate sdk-py-generate sdk-ts-generate
sdk-lint: sdk-go-lint sdk-py-lint sdk-ts-lint
sdk-test: sdk-go-test sdk-py-test sdk-ts-test
sdk-build: sdk-go-build sdk-py-build sdk-ts-build
sdk-clean: sdk-go-clean sdk-py-clean sdk-ts-clean

SDK_GO_DIR := sdk/go
SDK_PY_DIR := sdk/python
SDK_TS_DIR := sdk/ts
# orjson advisories with no fixed release yet; orjson arrives only through langsmith in the langchain extra. Remove each id once a fixed orjson is out.
PIP_AUDIT_IGNORE := PYSEC-2026-4403 PYSEC-2026-4405 PYSEC-2026-4406
SDK_OPENAPI3 := docs/.openapi3.yaml

sdk-go-generate: swagger $(GO_SWAGGER)
	rm -rf $(SDK_GO_DIR)/internal/gen
	mkdir -p $(SDK_GO_DIR)/internal/gen
	$(GO_SWAGGER) generate client -f docs/swagger.yaml -A marmot --target $(SDK_GO_DIR)/internal/gen
	cd $(SDK_GO_DIR) && GOWORK=off go mod tidy

sdk-go-lint:
	cd $(SDK_GO_DIR) && GOWORK=off $$(go env GOPATH)/bin/golangci-lint run --config=$(CURDIR)/.github/.golangci.yaml ./... -v

sdk-go-test:
	cd $(SDK_GO_DIR) && GOWORK=off go test ./...

sdk-go-build:
	cd $(SDK_GO_DIR) && GOWORK=off go build ./...

sdk-go-clean:
	rm -rf $(SDK_GO_DIR)/internal/gen

$(SDK_OPENAPI3): docs/swagger.yaml
	npx --yes swagger2openapi@7.0.8 docs/swagger.yaml --outfile $(SDK_OPENAPI3) --yaml

sdk-py-deps:
	@command -v uv >/dev/null 2>&1 || (echo "Installing uv $(UV_VERSION)..." && curl -LsSf https://astral.sh/uv/install.sh | UV_VERSION=$(UV_VERSION) sh)

sdk-py-install: sdk-py-deps
	cd $(SDK_PY_DIR) && uv sync --all-extras

sdk-py-generate: swagger sdk-py-install $(SDK_OPENAPI3)
# when bumping openapi-generator-cli, check for any changes in dependencies:
# generate to tmp path with `generateSourceCodeOnly=true` and cross-reference marmots/generated pyproject.toml
# when adding an API version, add namespacing
	rm -rf sdk/python/src/marmot/generated && \
	docker run --rm -v "$${PWD}:/local" openapitools/openapi-generator-cli:v7.28.0@sha256:249e571fca62e542534772bbc20a9f9f76bccedd3632c865a9c12a0450cbfb30 generate \
		-i /local/$(SDK_OPENAPI3) \
		-g python \
		-o /local/_tmp \
		--global-property apiDocs=false,modelDocs=false \
		--http-user-agent marmot-sdk-py \
		--library httpx \
		--additional-properties=lazyImports=true,generateSourceCodeOnly=true,supportHttpxSync=true,packageName=marmot.generated
	mv _tmp/marmot/generated sdk/python/src/marmot/ && rm -rf _tmp/
	make sdk-py-format

sdk-py-format: sdk-py-install
	cd $(SDK_PY_DIR) && uv run ruff check . --fix --unsafe-fixes
	cd $(SDK_PY_DIR) && uv run ruff format

sdk-py-lint: sdk-py-install
	cd $(SDK_PY_DIR) && uv run ruff check .
	cd $(SDK_PY_DIR) && uv run ruff format --check .
	cd $(SDK_PY_DIR) && uv run mypy src/marmot
	cd $(SDK_PY_DIR) && uv run mypy examples
	@cd $(SDK_PY_DIR) && for attempt in 1 2 3; do \
		if uv run pip-audit --skip-editable $(addprefix --ignore-vuln ,$(PIP_AUDIT_IGNORE)); then exit 0; fi; \
		if [ "$$attempt" -lt 3 ]; then \
			echo "pip-audit attempt $$attempt failed, retrying in $$((attempt * 10))s"; \
			sleep $$((attempt * 10)); \
		fi; \
	done; \
	echo "pip-audit failed after 3 attempts" >&2; exit 1

sdk-py-test: sdk-py-install
	cd $(SDK_PY_DIR) && uv run pytest

sdk-py-build:
	cd $(SDK_PY_DIR) && uv build

sdk-py-clean:
	rm -rf $(SDK_PY_DIR)/dist

sdk-ts-deps:
	@command -v pnpm >/dev/null 2>&1 || (echo "pnpm not installed; install via 'npm i -g pnpm' or corepack" && exit 1)

sdk-ts-install: sdk-ts-deps
	cd $(SDK_TS_DIR) && pnpm install --no-frozen-lockfile

sdk-ts-generate: swagger sdk-ts-install $(SDK_OPENAPI3)
	cd $(SDK_TS_DIR) && rm -rf src/_gen && mkdir -p src/_gen && \
		pnpm exec openapi-typescript ../../$(SDK_OPENAPI3) -o src/_gen/schema.ts && \
		node scripts/generate-models.mjs

sdk-ts-lint: sdk-ts-install
	cd $(SDK_TS_DIR) && pnpm run lint

sdk-ts-test: sdk-ts-generate
	cd $(SDK_TS_DIR) && pnpm run test

sdk-ts-build: sdk-ts-generate
	cd $(SDK_TS_DIR) && pnpm run build

sdk-ts-clean:
	rm -rf $(SDK_TS_DIR)/src/_gen $(SDK_TS_DIR)/dist $(SDK_TS_DIR)/node_modules

chart-test:
	docker run ${DOCKER_ARGS} --user root --entrypoint /bin/sh --rm -v $(CURDIR):/charts -w /charts helmunittest/helm-unittest:4.3.2-1.3.0@sha256:417b0cd795f7448a0489d4434997b032074a8c89268abc35f37a334621dd224e /charts/.github/test.sh

# Upgrades from an earlier chart with Helm 3 and Helm 4 on a kind cluster it makes and removes. Needs kind, kubectl and Docker.
chart-upgrade-test:
	./.github/chart-upgrade.sh

# What the admission policy of charts/marmot-kubernetes-tools admits, on a kind cluster it makes and removes. Needs kind, kubectl, helm, jq, Go and Docker. IMAGE names another Kubernetes version, such as kindest/node:v1.30.13.
chart-tools-policy-test:
	./.github/chart-tools-policy.sh $(IMAGE)

chart-lint:
	docker run ${DOCKER_ARGS} --env GIT_SAFE_DIR="true" --entrypoint /bin/sh --rm -v $(CURDIR):/charts -w /charts quay.io/helmpack/chart-testing:v3.15.0@sha256:54317f2d93730ea9ca1236e3d79cd95d74110b8d733b6ab124e5829209b5f4e4 /charts/.github/lint.sh
