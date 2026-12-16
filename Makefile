# Build, check and release kplan. `make check` runs everything CI runs.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# Local settings of the kplan wrapper, if any. `make build` compiles them in as the default
# module sources (see internal/constants/sources.go); the binaries `make release` builds never
# contain them, they always have the public defaults.
KPLAN_SETTINGS ?= $(firstword $(wildcard ../kplan-settings.mk ../../kplan-settings.mk))
-include $(patsubst %kplan-settings.mk,%kplan-local.mk,$(KPLAN_SETTINGS)) $(KPLAN_SETTINGS)
CONSTANTS := github.com/kplan-k8s/cli/internal/constants
SOURCE_LDFLAGS := $(if $(KPLAN_GIT),-X $(CONSTANTS).DefaultSchemaGit=$(KPLAN_GIT)/schema) \
	$(if $(KPLAN_KCL_OCI),-X $(CONSTANTS).DefaultKCLOCI=$(KPLAN_KCL_OCI))
TARGETS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.9.0

.PHONY: all check build install test race vet fmt fmt-check lint vuln completions release clean

all: fmt-check vet test build

check: all race lint vuln

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(strip $(LDFLAGS) $(SOURCE_LDFLAGS))' -o bin/kplan ./cmd/kplan

# Builds and installs bin/kplan to $(DESTDIR)$(BINDIR), /usr/local/bin by default; e.g.
# `make install PREFIX=~/.local` for ~/.local/bin, without root.
install: build
	install -d '$(DESTDIR)$(BINDIR)'
	install -m 0755 bin/kplan '$(DESTDIR)$(BINDIR)/kplan'

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w cmd internal

fmt-check:
	@out="$$(gofmt -l cmd internal)"; [ -z "$$out" ] || { echo "gofmt needed:"; echo "$$out"; exit 1; }

lint: fmt-check vet
	go run $(STATICCHECK) ./...

vuln:
	go run $(GOVULNCHECK) ./...


completions: build
	mkdir -p dist/completions
	bin/kplan completion bash >dist/completions/kplan.bash
	bin/kplan completion zsh >dist/completions/_kplan
	bin/kplan completion fish >dist/completions/kplan.fish
	bin/kplan completion powershell >dist/completions/kplan.ps1

# Static binaries for every target (TARGETS="os/arch ..." for fewer), shell completions and SHA256SUMS in dist/.
release: clean completions
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		out=dist/kplan_$(VERSION)_$${os}_$${arch}$$ext; echo "build $$out"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o $$out ./cmd/kplan || exit 1; \
	done
	cd dist && find . -type f ! -name SHA256SUMS | sed 's|^\./||' | LC_ALL=C sort | xargs sha256sum >SHA256SUMS

clean:
	rm -rf bin dist
