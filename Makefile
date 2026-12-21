BIN := tmux-sessions
PKG := ./cmd/tmux-sessions
TARGETS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@2026.2.2

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

.PHONY: build test lint cross dist clean

build:
	$(GOBUILD) -o $(BIN) $(PKG)

test:
	go test -race ./...

# gofmt -l prints files that need formatting; any output fails the target.
lint:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...
	go run $(STATICCHECK) ./...

cross:
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		echo "build dist/$(BIN)-$$os-$$arch"; \
		GOOS=$$os GOARCH=$$arch $(GOBUILD) -o dist/$(BIN)-$$os-$$arch $(PKG) || exit 1; \
	done

# Release archives: one tar.gz per target holding the binary and docs, plus
# checksums.txt. The release workflow uploads everything in dist/release.
# Archive names carry no version so releases/latest/download/<name> URLs in
# the README keep working; `tmux-sessions version` reports the version.
dist: clean cross
	@mkdir -p dist/release
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		name=$(BIN)_$${os}_$${arch}; \
		mkdir -p dist/stage/$$name; \
		cp dist/$(BIN)-$$os-$$arch dist/stage/$$name/$(BIN); \
		cp README.md dist/stage/$$name/; \
		if [ -f LICENSE ]; then cp LICENSE dist/stage/$$name/; fi; \
		tar -C dist/stage -czf dist/release/$$name.tar.gz $$name || exit 1; \
	done
	@cd dist/release && shasum -a 256 *.tar.gz > checksums.txt
	@ls -1 dist/release

clean:
	rm -rf dist $(BIN)
