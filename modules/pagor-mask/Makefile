SHELL := /bin/sh
export GOCACHE := $(CURDIR)/.work/cache
export GOPATH := $(CURDIR)/.work/gopath
export TMPDIR := $(CURDIR)/.work/tmp
export XDG_CONFIG_HOME := $(CURDIR)/.work/xdg
export GOTELEMETRY := off
export GOENV := off
export GOWORK := off
export GOTOOLCHAIN := local
export GOPROXY := off
export GOFLAGS := -mod=readonly

.PHONY: prepare build lint test
prepare:
	mkdir -p "$(TMPDIR)" "$(GOCACHE)" "$(GOPATH)" "$(XDG_CONFIG_HOME)" artifacts bin
build: prepare
	CGO_ENABLED=0 go build -trimpath -o bin/pagor-mask ./cmd/pagor-mask
lint: prepare
	go run ./internal/lint
	go vet ./...
test: prepare
	go build -race -o bin/pagor-mask-test ./cmd/pagor-mask
	PAGOR_MASK_TEST_BINARY="$(CURDIR)/bin/pagor-mask-test" PAGOR_MASK_TEST_ARTIFACTS="$(CURDIR)/artifacts" go test -race -count=1 -json ./e2e > artifacts/e2e.jsonl || { cat artifacts/e2e.jsonl; exit 1; }

MODEL_DIR ?= $(CURDIR)/models/astrlink-guard
.PHONY: model test-model package-model
model: build
	bin/pagor-mask -install-model "$(MODEL_DIR)"
test-model: build
	PAGOR_MASK_TEST_BINARY="$(CURDIR)/bin/pagor-mask" PAGOR_MASK_TEST_MODEL="$(abspath $(MODEL_DIR))" go test -count=1 -run '^TestAstrLink' -json ./e2e > artifacts/model-e2e.jsonl || { cat artifacts/model-e2e.jsonl; exit 1; }
package-model: model
	sh scripts/package-model.sh "$(abspath $(MODEL_DIR))"

.PHONY: package test-package
export VERSION
package: prepare
	sh scripts/package.sh
test-package: prepare
	test "$$(go env GOHOSTOS)" = linux
	tar -xzf ".work/packages/$$VERSION/pagor-mask-$$VERSION-linux-$$(go env GOHOSTARCH).tar.gz" -C "$(TMPDIR)"
	PAGOR_MASK_TEST_BINARY="$(TMPDIR)/pagor-mask/bin/pagor-mask" go test -count=1 -json ./e2e > artifacts/package-e2e.jsonl || { cat artifacts/package-e2e.jsonl; exit 1; }
