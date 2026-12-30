SHELL := /bin/sh
export GOCACHE := $(CURDIR)/.work/gocache
export GOPATH := $(CURDIR)/.work/gopath
export GOMODCACHE := $(CURDIR)/.work/modcache
export TMPDIR := $(CURDIR)/.work/tmp
export XDG_CONFIG_HOME := $(CURDIR)/.work/xdg
export GOTELEMETRY := off
export GOENV := off
export GOWORK := off
export GOTOOLCHAIN := auto
export GOFLAGS := -mod=readonly
export NPM_CONFIG_CACHE := $(CURDIR)/.work/npm

.PHONY: prepare build lint test test-e2e model test-model package-model
prepare:
	mkdir -p "$(TMPDIR)" "$(GOCACHE)" "$(GOPATH)" "$(GOMODCACHE)" "$(XDG_CONFIG_HOME)" artifacts bin
build: prepare
	CGO_ENABLED=0 go build -trimpath -o bin/cpa-guard .
node_modules/.package-lock.json: package.json package-lock.json
	npm ci --ignore-scripts --no-audit --no-fund
lint: prepare node_modules/.package-lock.json
	npm run lint:web
	go run ./internal/lint
	go vet ./...
test: prepare
	go build -race -o bin/cpa-guard-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" go test -race -count=1 -json ./... > artifacts/tests.jsonl || { cat artifacts/tests.jsonl; exit 1; }
test-e2e: prepare
	go build -race -o bin/cpa-guard-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" go test -race -count=1 -json ./e2e > artifacts/e2e.jsonl || { cat artifacts/e2e.jsonl; exit 1; }

.PHONY: test-token-quota
test-token-quota: prepare
	go build -race -o bin/cpa-guard-quota-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-quota-test" go test -race -count=1 -run '^(TestTokenQuota|TestGuardKey|TestWebSocket|TestRetry429HTTP|TestUpstreamFailure)' -json . ./e2e > artifacts/token-quota.jsonl || { cat artifacts/token-quota.jsonl; exit 1; }

.PHONY: test-websocket
test-websocket: prepare
	go build -race -o bin/cpa-guard-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" go test -race -count=1 -run '^TestWebSocket' -json ./e2e > artifacts/websocket.jsonl || { cat artifacts/websocket.jsonl; exit 1; }

MODEL_DIR ?= $(CURDIR)/models/astrlink-guard
model: build
	bin/cpa-guard -install-model "$(MODEL_DIR)"
test-model: build
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard" PAGOR_MASK_TEST_MODEL="$(abspath $(MODEL_DIR))" go test -count=1 -run '^TestAstrLink' -json ./e2e > artifacts/model-e2e.jsonl || { cat artifacts/model-e2e.jsonl; exit 1; }
package-model: model
	sh scripts/package-model.sh "$(abspath $(MODEL_DIR))"

.PHONY: test-model-race
test-model-race: prepare
	go build -race -tags=magpie_cpu -o bin/cpa-guard-model-race .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-model-race" PAGOR_MASK_TEST_MODEL="$(abspath $(MODEL_DIR))" go test -race -count=1 -run '^TestAstrLink' -json ./e2e > artifacts/model-race.jsonl || { cat artifacts/model-race.jsonl; exit 1; }

.PHONY: test-admin-ui
test-admin-ui: prepare
	go build -race -o bin/cpa-guard-ui-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-ui-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" CPA_GUARD_TEST_BROWSER=agent-browser AGENT_BROWSER_SOCKET_DIR="$(CURDIR)/.work/ab" AGENT_BROWSER_NO_VERSION_CHECK=1 go test -race -count=1 -run '^TestAuditBrowser' -json ./e2e > artifacts/admin-ui.jsonl || { cat artifacts/admin-ui.jsonl; exit 1; }

.PHONY: test-sessions
test-sessions: prepare
	go build -race -o bin/cpa-guard-session-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-session-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" go test -race -count=1 -run '^TestSession' -json ./e2e > artifacts/sessions.jsonl || { cat artifacts/sessions.jsonl; exit 1; }

.PHONY: test-codex-resume
test-codex-resume: prepare
	command -v codex
	command -v agent-browser
	go build -race -o bin/cpa-guard-resume-test .
	CPA_GUARD_TEST_BINARY="$(CURDIR)/bin/cpa-guard-resume-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" CPA_GUARD_TEST_CODEX="$$(command -v codex)" CPA_GUARD_TEST_BROWSER=agent-browser AGENT_BROWSER_SOCKET_DIR="$(CURDIR)/.work/ab" AGENT_BROWSER_NO_VERSION_CHECK=1 go test -race -count=1 -run '^(TestAuditBrowserSessions|TestCodexResumeFromGuard)$$' -json ./e2e > artifacts/codex-resume.jsonl || { cat artifacts/codex-resume.jsonl; exit 1; }
