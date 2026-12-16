# Knoll build entry points. Tools: Go, Bun (ui/), and for `desktop` a C toolchain
# (Xcode CLT on macOS; build-essential libgtk-3-dev libwebkit2gtk-4.1-dev on Linux).

VERSION ?= $(shell git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)
export VERSION
LDFLAGS := -s -w -X github.com/mburakdonmez/knoll/internal/buildinfo.Version=$(VERSION)
HOST_OS := $(shell go env GOOS)
EXE := $(if $(filter windows,$(HOST_OS)),.exe,)

DESKTOP_TAGS_darwin := desktop,production
DESKTOP_TAGS_linux := desktop,gtk3,production
DESKTOP_TAGS_windows := desktop,production
DESKTOP_LDFLAGS_windows := -H windowsgui
DESKTOP_CGO_windows := 0

UI_DIST := internal/web/dist/index.html
UI_SOURCES := $(shell find ui -path ui/node_modules -prune -o -type f -print 2>/dev/null)

.PHONY: all ui ui-check build test lint images desktop icons dist dist-cli dist-desktop dist-windows dist-linux-container release clean

all: build

## ui: install UI deps and build the SPA into internal/web/dist (embedded by the server)
ui: $(UI_DIST)

$(UI_DIST): $(UI_SOURCES)
	cd ui && bun install --frozen-lockfile && bun run build

## ui-check: fail when index.html points to assets that are missing (a partial or deleted build)
ui-check: $(UI_DIST)
	@missing=$$(grep -oE '/assets/[^"]+' $(UI_DIST) | sort -u | while read -r a; do [ -f "internal/web/dist$$a" ] || echo "$$a"; done); \
	if [ -n "$$missing" ]; then echo "UI build is incomplete, missing: $$missing. Run: rm $(UI_DIST) && make ui" >&2; exit 1; fi

## build: the knoll CLI/server for this machine (CGO_ENABLED=0) -> bin/knoll
build: ui-check
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/knoll$(EXE) ./cmd/knoll

## test: Go tests and UI tests
test:
	go test ./...
	cd ui && bun install --frozen-lockfile && bun run test

## lint: go vet, gofmt, UI typecheck + lint, workflow lint
lint:
	go vet ./...
	@out="$$(gofmt -l $$(git ls-files '*.go'))"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	cd ui && bun install --frozen-lockfile && bun run typecheck && bun run lint
	go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

## images: build the den images (knoll/desktop, knoll/shell) in the current Docker engine
images:
	go run ./images/build desktop shell

## icons: regenerate desktop/build/* from desktop/assets/*.svg (the outputs are committed)
icons:
	go run ./desktop/tools/assets icons

## desktop: the desktop app for this machine -> bin/knoll-desktop, plus bin/knoll next to it (the app keeps it on the PATH)
desktop: build
ifeq ($(HOST_OS),windows)
	go run ./desktop/tools/assets winres -version $(VERSION)
endif
	CGO_ENABLED=$(or $(DESKTOP_CGO_$(HOST_OS)),1) go build -tags $(DESKTOP_TAGS_$(HOST_OS)) -trimpath \
		-ldflags "$(LDFLAGS) $(DESKTOP_LDFLAGS_$(HOST_OS))" -o bin/knoll-desktop$(EXE) ./desktop

## dist: CLI archives for every platform plus the desktop packages of this OS -> dist/
dist: dist-cli dist-desktop

dist-cli: ui-check
	scripts/dist-cli.sh

dist-desktop: ui-check
ifeq ($(HOST_OS),darwin)
	scripts/package-macos.sh
else ifeq ($(HOST_OS),linux)
	scripts/package-linux.sh
else
	bash scripts/package-windows.sh
endif

## dist-windows: the Windows installer and .zip, cross-built on any OS (needs makensis) -> dist/
dist-windows: $(UI_DIST)
	scripts/package-windows.sh

## dist-linux-container: the Linux .deb and AppImage, built in an Ubuntu 22.04 container (KNOLL_LINUX_HOST for a remote Docker host) -> dist/
dist-linux-container: $(UI_DIST)
	scripts/package-linux-container.sh

## release: build and publish release RELEASE (make release RELEASE=0.3.0 RELEASE_FLAGS=--dry-run); see docs/releasing.md
release:
	@test -n "$(RELEASE)" || { echo "usage: make release RELEASE=x.y.z [RELEASE_FLAGS=--dry-run]"; exit 2; }
	scripts/release.sh $(RELEASE_FLAGS) $(RELEASE)

clean:
	rm -rf bin dist desktop/rsrc_windows_*.syso
