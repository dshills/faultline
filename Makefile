VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -X github.com/dshills/faultline/internal/version.Version=$(VERSION) -X github.com/dshills/faultline/internal/version.Commit=$(COMMIT)

.PHONY: build test race lint bench e2e acceptance dist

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

dist:
	for os in darwin linux; do for arch in amd64 arm64; do \
	  GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/faultline-$$os-$$arch ./cmd/faultline; \
	done; done
