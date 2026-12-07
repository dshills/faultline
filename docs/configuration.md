# Configuration

Faultline reads `.faultline/config.yaml` from the project root. `faultline init`
writes this default:

```yaml
spec: specs/SPEC.md
plan: specs/PLAN.md          # optional; ignored if the file doesn't exist
llm:
  provider: anthropic        # anthropic | openai | gemini | openrouter
  model: ""                  # required for extraction; there is no default
  max_repair_attempts: 2     # how often a failed extraction is sent back for repair
  timeout: 3m0s              # per LLM request
codegen:
  package_dir: internal/faultlinetwin   # where the generated Go package goes
explore:
  runs: 100000
  depth: 50
  mode: swarm                # random | swarm | exhaustive
  fault_rate: 0.05           # chance that a step is a fault
  timeout: 1m0s
freeze:
  min_runs: 100000           # a passing run must reach this many runs before freeze
conform:
  runs: 2000
  depth: 30
  step_timeout: 5s           # per adapter call
```

Unknown keys are rejected, so typos surface right away.

## Precedence

From highest to lowest:

1. Command-line flags (`--provider`, `--model`, `--seed`, `--runs`, …)
2. Environment variables: `FAULTLINE_LLM_PROVIDER`, `FAULTLINE_LLM_MODEL`,
   `FAULTLINE_SEED`
3. `.faultline/config.yaml`
4. Built-in defaults

## LLM providers

Only extraction uses an LLM. Faultline reads the API key **only** from the
provider's standard environment variable, and never writes it to disk, caches
or reports.

| `llm.provider` | API key variable | Models we tested |
|----------------|------------------|------------------|
| `anthropic` | `ANTHROPIC_API_KEY` | `claude-sonnet-5-5` |
| `openai` | `OPENAI_API_KEY` | `gpt-5.2` |
| `gemini` | `GEMINI_API_KEY` | `gemini-3.5-flash` |
| `openrouter` | `OPENROUTER_API_KEY` | `openai/gpt-6.1-terra` |

Any current model from these providers should work. Faultline asks for
structured JSON output, and when a provider or model doesn't support that, it
falls back to asking for JSON in the prompt. Either way, the local validator
has the final say on what is accepted.

Extraction results are cached under `.faultline/cache/`. The cache is keyed by
the spec and plan contents, the provider, the model and the prompt version, so
running `extract --force` again on unchanged inputs is free. Use `--no-cache`
to always call the LLM.

## Other environment variables

| Variable | Effect |
|----------|--------|
| `FAULTLINE_GO` | Path to the `go` binary used to build the harness. Default: `go` on `PATH`. |
| `NO_COLOR` | Disables colored output (same as `--no-color`). |

## Project layout

```
<project root>/
├── specs/SPEC.md, specs/PLAN.md
├── .faultline/
│   ├── config.yaml          # configuration
│   ├── .gitignore           # ignores build/ and cache/
│   ├── twin.yaml            # the twin: commit it
│   ├── coverage.json        # assumptions and uncovered sections from the last extraction
│   ├── faultline.lock       # freeze record: commit it
│   ├── corpus/              # saved counterexamples and divergences: commit it
│   ├── build/               # generated harness module (ignored)
│   └── cache/               # extraction cache, harness binaries, last-run.json (ignored)
└── internal/faultlinetwin/  # generated Go twin package: commit it
```

Extraction may also leave `.faultline/twin.yaml.bak` (after `--force`) and
`.faultline/twin.rejected.yaml` (when every repair failed).

The generated package lives outside `.faultline/` because a Go import path
can't contain an element that begins with `.`. Change its location with
`codegen.package_dir`.
