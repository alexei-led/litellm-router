SHELL := /bin/bash

GOLANGCI_LINT_VERSION := 2.16.0
SHELLCHECK_VERSION := 0.12.0
SHFMT_VERSION := 3.15.0
HADOLINT_VERSION := 2.16.1
MARKDOWNLINT_VERSION := 0.24.2
ACTIONLINT_VERSION := 1.7.12
ZIZMOR_VERSION := 1.33.1
GIT_CLIFF_VERSION := 2.14.2
export RELEASE_DIR ?= dist
export RELEASE_TAG
PY := uv run --no-project --python "$$(<.python-version)"

.PHONY: lint-tools-linux lint-tools-docs-linux check check-fast lint lint-code lint-go lint-python lint-shell lint-docker lint-docs lint-workflows lint-repo test-go test-py test-eval test-integration release-dry-run
check: check-fast test-integration
check-fast: lint test-go test-py test-eval test-e2e-controls check-capability
lint: lint-code lint-docs lint-repo
lint-code: lint-go lint-python lint-shell lint-docker lint-workflows lint-compose

# GitHub's Linux x64 runners bootstrap tools here from the same pins as lint.
lint-tools-linux:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCI_LINT_VERSION)
	go install mvdan.cc/sh/v3/cmd/shfmt@v$(SHFMT_VERSION)
	bash tools/check-lint-tools.sh "$(SHELLCHECK_VERSION)" "$(HADOLINT_VERSION)"

lint-tools-docs-linux:
	npm install --prefix "$$RUNNER_TEMP/markdownlint" --ignore-scripts --no-audit --no-fund markdownlint-cli2@$(MARKDOWNLINT_VERSION)

lint-go:
	@[[ $$(golangci-lint version) == *' version $(GOLANGCI_LINT_VERSION) '* ]] || { printf '%s\n' 'Install golangci-lint $(GOLANGCI_LINT_VERSION)' >&2; exit 1; }
	cd src/service && golangci-lint run -c ../../.golangci.yaml

lint-python:
	uv run --locked --python "$$(<.python-version)" ruff check .
	uv run --locked --python "$$(<.python-version)" ruff format --check .
	bash tools/check-python-version.sh

lint-shell:
	@[[ $$(shellcheck --version) == *'version: $(SHELLCHECK_VERSION)'$$'\n'* ]] || { printf '%s\n' 'Install ShellCheck $(SHELLCHECK_VERSION)' >&2; exit 1; }
	@[[ $$(shfmt --version) == '$(SHFMT_VERSION)' || $$(shfmt --version) == 'v$(SHFMT_VERSION)' ]] || { printf '%s\n' 'Install shfmt $(SHFMT_VERSION)' >&2; exit 1; }
	set -o pipefail; git ls-files -z '*.sh' ':(exclude)tests/eval/tasks/**' | xargs -0 shellcheck
	set -o pipefail; git ls-files -z '*.sh' ':(exclude)tests/eval/tasks/**' | xargs -0 shfmt -d

lint-docker:
	@[[ $$(hadolint --version) == *' $(HADOLINT_VERSION)' ]] || { printf '%s\n' 'Install hadolint $(HADOLINT_VERSION)' >&2; exit 1; }
	set -o pipefail; git ls-files -z '*Dockerfile' ':(exclude)tests/eval/tasks/**' | xargs -0 hadolint

lint-docs:
	@[[ $$(markdownlint-cli2 --version) == 'markdownlint-cli2 v$(MARKDOWNLINT_VERSION) '* ]] || { printf '%s\n' 'Install markdownlint-cli2 $(MARKDOWNLINT_VERSION)' >&2; exit 1; }
	set -o pipefail; git ls-files -z '*.md' ':(exclude)tests/eval/tasks/**' | xargs -0 markdownlint-cli2
	set -o pipefail; git ls-files -z '*.svg' | xargs -0 xmllint --nonet --noout
	python3 -I tools/check-docs-links

lint-workflows:
	go run github.com/rhysd/actionlint/cmd/actionlint@v$(ACTIONLINT_VERSION)
	uvx zizmor==$(ZIZMOR_VERSION) --offline .github/workflows

lint-repo:
	bash tools/check-repo.sh
	python3 -BI tools/test_check_ci_bases.py
	python3 -BI tools/claude-hooks/test-pre-tool-use.py

.PHONY: lint-compose lint-secrets hooks-install hook-tool-pins
lint-compose:
	$(PY) --with-requirements src/adapter/tests/requirements.txt python -BI tools/check-compose-mounts.py

hook-tool-pins:
	@printf '%s\n' '$(SHELLCHECK_VERSION) $(SHFMT_VERSION) $(MARKDOWNLINT_VERSION) $(HADOLINT_VERSION)'
lint-secrets:
	bash tools/precommit/hook.sh gitleaks-history

hooks-install:
	prek install --hook-type pre-commit --hook-type pre-push

.PHONY: capability check-capability
capability:
	node tools/capability/check-evidence.mjs --write

check-capability:
	node --test tools/capability/test/*.test.mjs
	node tools/capability/check-evidence.mjs

# REDIS_URL must point to a disposable Redis test database, never a live stack.
test-go:
	@test -n "$$REDIS_URL" || { printf '%s\n' 'Set REDIS_URL to a disposable loopback Redis DB 15.' >&2; exit 1; }
	go -C src/service test ./... -race -count=1
	go -C src/service test ./internal/state/redis -run '^TestBeginLatency$$' -count=1 -p 1 -v

# CI supplies the matrix version; local checks use the minimum pin.
LITELLM_REQ = $(if $(LITELLM_TEST_VERSION),--with "litellm[proxy]==$(LITELLM_TEST_VERSION)",--with-requirements src/adapter/tests/requirements-litellm.txt)
test-py:
	$(PY) --with-requirements src/adapter/tests/requirements.txt $(LITELLM_REQ) python -B -m pytest -q -ra --durations=20 src/adapter/tests deploy/compose/tests/test_init.py experiments/perf/r1 experiments/adaptive experiments/cache tools/test_check_alias_defaults.py

test-eval:
	$(PY) --with-requirements tests/eval/tests/requirements.txt python -B -m pytest -q -ra --durations=20 tests/eval/tests

test-integration:
	bash tools/check-python-version.sh --image
	deploy/compose/scripts/init.sh
	$(PY) --with-requirements tests/integration/requirements.txt python -B -m pytest -q -s -ra --durations=20 tests/integration

.PHONY: e2e-local test-e2e-controls
test-e2e-controls:
	$(PY) --with-requirements tests/integration/requirements.txt python -B -m pytest -q --import-mode=importlib --confcutdir tests/integration/e2e tests/integration/e2e/checks.py

e2e-local: test-e2e-controls
	deploy/compose/scripts/init.sh
	$(PY) python -B -m tests.integration.e2e.run --local all

# Build what the tag workflow publishes, without writing to Git or GitHub.
release-dry-run:
	@test "$$(git-cliff --version)" = 'git-cliff $(GIT_CLIFF_VERSION)' || { printf '%s\n' 'Install git-cliff $(GIT_CLIFF_VERSION)' >&2; exit 1; }
	bash tools/release-bundle.sh "$$RELEASE_TAG" "$$RELEASE_DIR"
