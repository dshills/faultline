# Developing Faultline

## Build and test

```sh
make build        # bin/faultline, with version and commit stamped in
make test         # go test ./...
make race         # go test -race ./...
make lint         # golangci-lint run ./...
make e2e          # end-to-end tests against the built binary (-tags e2etest)
make acceptance   # reference models and acceptance criteria (-tags acceptance, up to 60m)
make bench        # benchmarks
make perf         # manual P1–P4 performance measurement (scripts/perf.sh)
make dist         # cross-compile darwin/linux × amd64/arm64 into dist/
```

## Repository map

| Path | What lives there |
|------|------------------|
| `cmd/faultline` | The CLI entry point. |
| `internal/cli` | Commands, flags, harness invocation and reports. |
| `internal/extract`, `internal/llm` | Extraction prompt, repair loop, cache and provider clients. |
| `internal/ir`, `internal/expr`, `internal/validate` | The twin format, the expression language and its allow-list, and static checks. |
| `internal/codegen`, `internal/build` | Go code generation and the harness build. |
| `twinrt/` | The runtime linked into every harness: values, explorer, shrinker, conformance engine. |
| `conformance/` | The public Go package used by Go adapters. |
| `testdata/models` | Hand-written reference models, each with a buggy and a fixed variant. |
| `testdata/e2e`, `testdata/conform` | End-to-end and conformance fixture projects. |
| `specs/` | The specification (`SPEC.md`) and the implementation plan (`PLAN.md`). |

## Test suites

- **Unit and property tests** run with `go test ./...`.
- **End-to-end tests** (`internal/e2e`, build tag `e2etest`) build the real
  binary and run `init → check → freeze → status → replay → shrink` on fixture
  projects. They use a fake LLM provider that is compiled only into test
  builds. They also run every command twice and compare the outputs byte for
  byte.
- **Acceptance tests** (`internal/acceptance`, build tag `acceptance`) run every
  reference model exhaustively and across 10 seeds × 100,000 swarm runs. They
  check that each buggy variant fails with its expected minimal trace and each
  fixed variant passes.
- **Fuzzing:** `FuzzExpr` runs for 30 s in CI and longer every night.

## CI

CI tests linux/amd64, linux/arm64, darwin/arm64 and darwin/amd64. It also runs
the e2e suite on Linux and macOS, an offline job inside `unshare -rn`, lint,
and a short fuzz. A nightly workflow runs long fuzzing and the acceptance
suite.

## Performance

Targets and the latest measurements are in [perf.md](perf.md).
