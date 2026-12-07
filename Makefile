VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -X github.com/dshills/faultline/internal/version.Version=$(VERSION) -X github.com/dshills/faultline/internal/version.Commit=$(COMMIT)

.PHONY: build test race lint bench e2e acceptance perf dist

build:
	go build -ldflags "$(LDFLAGS)" -o bin/faultline ./cmd/faultline

test:
	go test ./...

race:
	go test -race ./...

lint:
	golangci-lint run ./...

bench:
	go test -run '^$$' -bench . ./...

e2e:
	go test -tags e2etest ./internal/e2e/...

acceptance:
	go test -tags acceptance -timeout 60m ./internal/acceptance/...

# Manual P1-P4 measurement on the reference machine (SPEC.md §8.9).
perf:
	bash scripts/perf.sh

# dist cross-compiles static release binaries and SHA256SUMS into dist/.
# The release workflow (.github/workflows/release.yml) runs this target.
dist:
	rm -rf dist && mkdir -p dist
	for os in darwin linux; do for arch in amd64 arm64; do \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/faultline-$$os-$$arch ./cmd/faultline || exit 1; \
	done; done
	cd dist && if command -v sha256sum >/dev/null; then sha256sum faultline-* > SHA256SUMS; else shasum -a 256 faultline-* > SHA256SUMS; fi