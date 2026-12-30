# thinkpol-vpn development targets. `make help` lists them.

# Every go command here, the dev tools' builds included, runs the toolchain
# go.mod's toolchain line names, whatever the host's default Go is: under
# GOTOOLCHAIN=auto that line is only a minimum, so a newer local Go would
# run as is, and govulncheck and the tests would see its standard library.
# `make GOTOOLCHAIN=...` still overrides it. Go drops the toolchain line
# when it equals the go line, so that line is the fallback: an empty
# GOTOOLCHAIN would mean auto again.
GO_TOOLCHAIN := $(shell sed -nE 's/^toolchain[[:space:]]+(go[0-9.]+).*/\1/p' go.mod)
ifeq ($(GO_TOOLCHAIN),)
GO_TOOLCHAIN := $(shell sed -nE 's/^go[[:space:]]+([0-9.]+).*/go\1/p' go.mod)
endif
ifeq ($(GO_TOOLCHAIN),)
$(error go.mod names no toolchain and no go version)
endif
export GOTOOLCHAIN := $(GO_TOOLCHAIN)

# Dev tools, pinned, installed per checkout into bin/tools (lint and proto
# install them on first use). Bumping a version or the toolchain reinstalls
# them all: govulncheck built by one Go fails on another's standard library.
GOLANGCI_LINT_VERSION := v2.14.0
BUF_VERSION := v1.73.0
PROTOC_GEN_GO_VERSION := v1.36.12
PROTOC_GEN_GO_GRPC_VERSION := v1.6.2
GOVULNCHECK_VERSION := v1.9.0
ARCHCHECK_VERSION := v0.2.0

TOOLS := $(CURDIR)/bin/tools
TOOLS_STAMP := $(TOOLS)/.installed-$(GOTOOLCHAIN)-$(GOLANGCI_LINT_VERSION)-$(BUF_VERSION)-$(PROTOC_GEN_GO_VERSION)-$(PROTOC_GEN_GO_GRPC_VERSION)-$(GOVULNCHECK_VERSION)-$(ARCHCHECK_VERSION)

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

# The OSes the binary ships for: lint vets each, so OS-specific files are
# checked on any host.
LINT_GOOS := darwin linux windows
# Pure Go, no cgo (DESIGN.md "Repository layout").
NOCGO_PKGS := ./internal/dataplane/... ./netmap/... ./lists/... ./linksettings/... ./internal/shaping/... ./join/... ./telemetry/... ./internal/agent/domain/... ./internal/agent/application/... ./internal/agent/adapters/...
# What must build for Android: the above minus the desktop-only packages.
DESKTOP_ONLY_RE := /internal/dataplane/(tun|egress|firewall)(/|$$)

# The branch the protobuf schemas must stay wire-compatible with.
BUF_BREAKING_AGAINST ?= master

# cgo is off unless a target turns it on (test-race).
export CGO_ENABLED := 0

release dist: export GOWORK := off

.PHONY: help build build-windows release dist test test-race plugin-test lint vulncheck nocgo proto-check fmt proto tools lab lab-test lab-perf lab-gotest lab-dpi lab-down lab-seccomp lab-seccomp-check

help: ## list targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-17s %s\n", $$1, $$2}'

build: ## build bin/thinkpol for this machine
	go build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/thinkpol ./cmd/thinkpol

# Wintun, the TUN driver thinkpol.exe carries (internal/dataplane/tun). The hash
# is of the zip, as https://www.wintun.net publishes it.
WINTUN_VERSION := 0.14.1
WINTUN_SHA256 := 07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51
WINTUN_ZIP := bin/wintun-$(WINTUN_VERSION).zip
WINTUN_DLL := internal/dataplane/tun/wintun.dll

$(WINTUN_ZIP):
	@mkdir -p bin
	curl -fsSL -o $@ https://www.wintun.net/builds/$(notdir $@)

# The DLL is taken from a zip checked in the same step, on every build: a
# stale or damaged copy never gets in.
build-windows: $(WINTUN_ZIP) ## build bin/thinkpol.exe, with wintun.dll inside, and bin/thinkpol-probe.exe, for Windows x64 (needs the network once)
	@python3 -c 'import hashlib, io, sys, zipfile; z = open(sys.argv[1], "rb").read(); hashlib.sha256(z).hexdigest() == sys.argv[2] or sys.exit(sys.argv[1] + " is not the pinned one: remove it and try again"); open(sys.argv[3], "wb").write(zipfile.ZipFile(io.BytesIO(z)).read("wintun/bin/amd64/wintun.dll"))' $(WINTUN_ZIP) $(WINTUN_SHA256) $(WINTUN_DLL)
	GOOS=windows GOARCH=amd64 go build -trimpath -tags wintun_embed -ldflags "-X main.version=$(VERSION)" -o bin/thinkpol.exe ./cmd/thinkpol
	GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/thinkpol-probe.exe ./cmd/thinkpol-probe

# VERSION=v0.5.0-try makes them without a tag. After the build the checkout is
# looked at again: nothing may have changed meanwhile.
RELEASE_VERSION = python3 -B release/files.py version $(if $(filter command,$(origin VERSION)),--try '$(VERSION)') .

release: ## the files of a version for its release page, into dist/
	@version=$$($(RELEASE_VERSION)) && $(MAKE) --no-print-directory VERSION=$$version dist && $(RELEASE_VERSION)

dist:
	mkdir -p dist
	for arch in amd64 arm64; do \
		out=bin/release/$$arch && mkdir -p $$out && export GOOS=linux GOARCH=$$arch && \
		go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $$out/thinkpol ./cmd/thinkpol && \
		python3 -B release/files.py licences --text LICENSE --go . ./cmd/thinkpol linux/$$arch > $$out/licences.txt && \
		python3 -B release/files.py pack dist/thinkpol-linux-$$arch.tar.gz $$out/thinkpol $$out/licences.txt || exit 1; \
	done
	python3 -B release/files.py check dist $(VERSION) .

# test, test-race, lab-test and lab-gotest start with this, because lab/devicetest/safety refuses group-writable dirs: under a group-writable umask (0002) its tests' temp dirs are refused and they fail.
TEST_UMASK := umask 022

test: ## unit tests (lab tests skip outside the lab)
	$(TEST_UMASK) && go test ./... && cd mobile && go test ./...
	python3 -B release/files_test.py

test-race: ## unit tests with the race detector (needs cgo)
	$(TEST_UMASK) && CGO_ENABLED=1 go test -race ./... && cd mobile && CGO_ENABLED=1 go test -race ./...

plugin-test: export THINKPOL_PLUGIN = $(abspath $(PROGRAM))
plugin-test: export THINKPOL_PLUGIN_OPTIONS = $(value OPTIONS)
plugin-test: export THINKPOL_PLUGIN_LISTEN_SETTINGS = $(value LISTEN_SETTINGS)
plugin-test: export THINKPOL_PLUGIN_DIAL_SETTINGS = $(value DIAL_SETTINGS)
plugin-test: ## test a transport plugin's program: PROGRAM=/path/to/it (docs/writing-a-transport.md)
	@test -x "$$THINKPOL_PLUGIN" || { echo "PROGRAM=/path/to/the/program is required" >&2; exit 2; }
	$(TEST_UMASK) && go test -count=1 -run '^TestConformance$$' ./internal/dataplane/transport/program $(if $(V),-v)

lint: $(TOOLS_STAMP) ## gofmt, the exported packages' pages, archcheck, then go vet + golangci-lint per OS (lab tests included), the Android build, the no-cgo check and vulncheck
	@goroot=$$(go env GOROOT) || exit 1; \
	out=$$("$$goroot/bin/gofmt" -l . 2>&1) || { echo "$$out"; exit 1; }; \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	@echo "the exported packages' pages lead nowhere a reader can't go"
	@go test ./internal/docpages
	@echo "archcheck: go-kernel's architecture docs"
	@$(TOOLS)/archcheck
	@for os in $(LINT_GOOS); do \
		echo "go vet + golangci-lint, GOOS=$$os"; \
		GOOS=$$os go vet -tags lab ./... || exit 1; \
		GOOS=$$os $(TOOLS)/golangci-lint run --build-tags lab --allow-serial-runners ./... || exit 1; \
	done
	@echo "go vet + golangci-lint, GOOS=windows with wintun.dll (a stand-in: lint needs no download)"
	@mkdir -p bin && echo '{"Replace": {"$(CURDIR)/$(WINTUN_DLL)": "$(CURDIR)/go.mod"}}' > bin/wintun-overlay.json
	@export GOOS=windows GOFLAGS="$$GOFLAGS -overlay=$(CURDIR)/bin/wintun-overlay.json"; \
	go vet -tags wintun_embed ./internal/dataplane/tun && \
	$(TOOLS)/golangci-lint run --build-tags wintun_embed --allow-serial-runners ./internal/dataplane/tun
	@echo "build for android/arm64"
	@pkgs=$$(GOOS=android GOARCH=arm64 go list $(NOCGO_PKGS)) || exit 1; \
	pkgs=$$(echo "$$pkgs" | grep -vE '$(DESKTOP_ONLY_RE)'); \
	if [ -z "$$pkgs" ]; then echo "no packages to build for android"; exit 1; fi; \
	GOOS=android GOARCH=arm64 go build $$pkgs
	@echo "mobile/: go vet + golangci-lint, GOOS=android"
	@cd mobile && export GOOS=android GOARCH=arm64 && go vet ./... && $(TOOLS)/golangci-lint run --config ../.golangci.yml --allow-serial-runners ./...
	@$(MAKE) --no-print-directory nocgo
	@$(MAKE) --no-print-directory proto-check
	@$(MAKE) --no-print-directory lab-seccomp-check
	@$(MAKE) --no-print-directory vulncheck

# govulncheck fetches the Go vulnerability database (vuln.go.dev) on every
# run, so lint needs the network; a scan takes seconds. It reports only
# vulnerabilities our code can reach, per OS we ship for (Android too).
vulncheck: $(TOOLS_STAMP) ## govulncheck per OS, Android included: fail on a known vulnerability in reachable code (needs the network)
	@for os in $(LINT_GOOS) android; do \
		echo "govulncheck, GOOS=$$os"; \
		GOOS=$$os GOARCH=$$([ $$os = android ] && echo arm64 || go env GOARCH) $(TOOLS)/govulncheck ./... || exit 1; \
	done
	@echo "govulncheck, mobile/"
	@cd mobile && GOOS=android GOARCH=arm64 $(TOOLS)/govulncheck ./...

nocgo: ## fail if the data plane, the map or the lists depend on cgo
	@for os in $(LINT_GOOS) android; do \
		out=$$(CGO_ENABLED=1 GOOS=$$os go list -deps -f '{{if and (not .Standard) .CgoFiles}}{{.ImportPath}}{{end}}' $(NOCGO_PKGS)) || exit 1; \
		if [ -n "$$out" ]; then echo "cgo in pure Go packages (GOOS=$$os):"; echo "$$out"; exit 1; fi; \
	done
	@echo "no cgo in $(NOCGO_PKGS)"

fmt: ## format everything
	"$$(go env GOROOT)/bin/gofmt" -w .

# protoc-gen-go leaves a blank line between a schema's comment and the package
# clause, so the Go package would have no documentation. One file of a package
# is enough: not the _grpc one, which has the same comment.
PROTO_DOCS = find $(1) -name '*.pb.go' ! -name '*_grpc.pb.go' -exec perl -0pi -e 's|(\n// source: \S+\n\n(?://[^\n]*\n)+)\n(package )|$$1$$2|' {} +

proto-check: $(TOOLS_STAMP) ## buf lint, proto/gen up to date, no wire-breaking change against $(BUF_BREAKING_AGAINST)
	@if [ -z "$$(find proto -name '*.proto' -not -path 'proto/gen/*')" ]; then echo "proto: no .proto files yet"; exit 0; fi; \
	(cd proto && $(TOOLS)/buf lint) || exit 1; \
	tmp=$$(mktemp -d) || exit 1; trap 'rm -rf "$$tmp"' EXIT; \
	(cd proto && PATH="$(TOOLS):$$PATH" $(TOOLS)/buf generate -o "$$tmp") && $(call PROTO_DOCS,"$$tmp") || exit 1; \
	if ! diff -r "$$tmp/gen" proto/gen >/dev/null; then echo "proto/gen is stale, run make proto:"; diff -r "$$tmp/gen" proto/gen | head -20; exit 1; fi; \
	if git ls-tree -r --name-only "$(BUF_BREAKING_AGAINST)" -- proto 2>/dev/null | grep -v '^proto/gen/' | grep -q '\.proto$$'; then \
		echo "buf breaking against $(BUF_BREAKING_AGAINST)"; \
		(cd proto && $(TOOLS)/buf breaking --against "$$(git rev-parse --path-format=absolute --git-common-dir)#ref=$(BUF_BREAKING_AGAINST),subdir=proto") || exit 1; \
	else echo "buf breaking: $(BUF_BREAKING_AGAINST) has no schemas yet, skipped"; fi

proto: $(TOOLS_STAMP) ## lint the protobuf schemas and regenerate proto/gen
	@if [ -z "$$(find proto -name '*.proto' -not -path 'proto/gen/*')" ]; then echo "proto: no .proto files yet"; exit 0; fi; \
	(cd proto && $(TOOLS)/buf lint && PATH="$(TOOLS):$$PATH" $(TOOLS)/buf generate) && $(call PROTO_DOCS,proto/gen)

tools: $(TOOLS_STAMP) ## install the pinned dev tools into bin/tools

$(TOOLS_STAMP):
	rm -rf $(TOOLS) && mkdir -p $(TOOLS)
	GOBIN=$(TOOLS) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	GOBIN=$(TOOLS) go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
	GOBIN=$(TOOLS) go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	GOBIN=$(TOOLS) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)
	GOBIN=$(TOOLS) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	GOBIN=$(TOOLS) go install github.com/KucherenkoIvan/go-kernel/archcheck/cmd/archcheck@$(ARCHCHECK_VERSION)
	touch $@

# The lab (lab/README.md): every run in one Docker container of its own.
LABCTL := go run -trimpath -buildvcs=false ./lab/labctl

lab: lab-test ## the lab suite

lab-test: ## the lab's tests, and every package's that need a lab node (V=1: each test's time)
	@$(TEST_UMASK); $(LABCTL) test $(if $(V),-v)

# RUN and SKIP reach labctl unexpanded, so a regexp's $ anchors and $/
# separators aren't read as make variables.
lab-gotest: export LAB_RUN = $(value RUN)
lab-gotest: export LAB_SKIP = $(value SKIP)
lab-gotest: ## run PKG's tests in the lab, each package but ./lab in a node (PKG=./internal/... required, RUN=regexp SKIP=regexp COUNT=n LAB_TIMEOUT=d)
	$(if $(PKG),,$(error lab-gotest needs PKG, e.g. PKG=./internal/dataplane/netcfg/...; make lab-test runs what needs the lab))
	@$(TEST_UMASK); $(LABCTL) test -v -run "$$LAB_RUN" -skip "$$LAB_SKIP" $(if $(COUNT),-count $(COUNT)) $(if $(LAB_TIMEOUT),-timeout $(LAB_TIMEOUT)) $(PKG)

# Tests that judge speed: they check THINKPOL_LAB_PERF and are named
# Test…Throughput, in these packages (a new one adds its package here).
LAB_PERF_PKGS ?= ./internal/agent/supervisor

lab-perf: ## the tests that judge speed: run them with nothing else on the machine
	THINKPOL_LAB_PERF=1 $(LABCTL) test -v -run 'Throughput$$' $(LAB_PERF_PKGS)

lab-dpi: ## what traffic-inspection tools we didn't write call each transport, beside a real browser (lab/README.md, "Outside tools")
	$(LABCTL) test -v -run '^TestOutsideTools$$' ./lab

lab-seccomp: ## regenerate lab/seccomp.json from the moby/profiles/seccomp lab/seccompgen pins (needs the network once)
	cd lab/seccompgen && go run . -o ../seccomp.json

# A hand edit of lab/seccomp.json (a syscall added to an allow rule) passes
# every test that reads it; only regenerating it shows the drift.
lab-seccomp-check: ## fail if lab/seccomp.json isn't what make lab-seccomp generates (needs the network once, as vulncheck does)
	@tmp=$$(mktemp) || exit 1; \
	trap 'rm -f "$$tmp"' EXIT; \
	( cd lab/seccompgen && go run . -o "$$tmp" ) >/dev/null || exit 1; \
	cmp -s "$$tmp" lab/seccomp.json || { echo "lab/seccomp.json differs from what make lab-seccomp generates: run make lab-seccomp, don't edit the file"; exit 1; }

lab-down: ## remove what this checkout's lab runs left
	$(LABCTL) down
