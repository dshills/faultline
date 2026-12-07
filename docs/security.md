# Determinism, offline use and security

## Only extraction touches the network

`extract`, and `check` when `twin.yaml` doesn't exist yet, are the only
commands that call an LLM or use the network. Everything else runs offline:

- The harness is built with `GOPROXY=off` against a copy of the Faultline
  runtime embedded in the binary.
- CI enforces this by running the non-extracting test suite inside a Linux
  network namespace with no network (`unshare -rn`).

## Results are reproducible

With the same twin, seed, flags and Faultline version, output is
byte-identical except for timing fields (`duration_ms`, `runs_per_sec`) and
the worker count.

- The seed is always printed. Pass it back with `--seed` to repeat any result.
- `--workers` changes speed, never results.
- The one exception is a run cut short by `--timeout`.
- For `conform`, the event sequence is deterministic only as long as your
  implementation's responses are.

## LLM output is treated as untrusted

- Extraction output is validated and repaired, never executed directly.
- Expressions in the twin are parsed and checked against an allow-list of
  syntax before any code is generated. Nothing in a twin can reach the file
  system, the network or other processes.
- The generated Go package imports only the Faultline runtime (`twinrt`) and
  does no I/O. Tests check both properties on every generated file.
- The runtime itself may import only an allow-listed set of standard library
  packages. `os`, `os/exec`, `net`, `syscall`, `unsafe` and similar packages
  are forbidden, and a test enforces this.
- The harness entry point comes from a fixed template, never from the twin.
  It runs locally with your privileges.

## Your data

- Spec and plan contents are sent only to the provider you configured, and
  only during extraction.
- API keys are read only from environment variables. They are never written
  to files, caches or reports, and `--verbose` output redacts them.
- Extraction results are cached locally in `.faultline/cache/`, which is
  ignored by git.

## Adapters

A `conform --cmd` adapter runs exactly as you specify it, without a shell.
Faultline never builds commands from twin or spec content.

For the normative rules, see SPEC
[§3.2](../specs/SPEC.md#32-determinism-boundary) and
[§17](../specs/SPEC.md#17-security-and-privacy).
