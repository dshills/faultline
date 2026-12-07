package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/extract"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/llm"
	"github.com/dshills/faultline/internal/redact"
	"github.com/dshills/faultline/internal/validate"
)

// extractMaxTokens bounds one IR response. IRs for small specs are a few
// thousand tokens; repair prompts echo the candidate, so leave headroom.
const extractMaxTokens = 32000

func (a *App) extractCmd() *cobra.Command {
	var force, noCache bool
	cmd := &cobra.Command{
		Use:   "extract",
		Short: "Generate twin.yaml from the spec and plan (uses an LLM)",
		Long: `Send the spec (and plan, if any) to the configured LLM provider and write
the resulting Twin IR to .faultline/twin.yaml, plus .faultline/coverage.json
listing the model's assumptions and spec sections with no IR reference.

The returned IR is validated; on errors the diagnostics are sent back for
repair up to llm.max_repair_attempts times. If it still fails, the last
candidate is written to .faultline/twin.rejected.yaml and extract exits 3.

extract refuses to overwrite an existing twin.yaml (exit 2) unless --force
is given; the old file is then saved to twin.yaml.bak. Responses are cached
under .faultline/cache/extract/ unless --no-cache is given.

The API key is read from the provider's environment variable:
ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, or OPENROUTER_API_KEY.`,
		Example: `  faultline extract
  faultline extract --provider anthropic --model <model> --force
  faultline extract --plan="" --no-cache`,
		Args: cobra.NoArgs,
	}
	llmFlags(cmd)
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing twin.yaml (saved to twin.yaml.bak)")
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "bypass the extraction cache")
	cmd.RunE = a.run(func(cmd *cobra.Command, _ []string) error {
		_, err := a.extract(cmd.Context(), force, noCache)
		return err
	})
	return cmd
}

// secrets returns the API key values to scrub from all output.
func (a *App) secrets() []string {
	return redact.Secrets(func(k string) (string, bool) {
		v, ok := a.Env[k]
		return v, ok
	})
}

// logger returns the --verbose logger on stderr with secrets redacted, or
// one that discards everything.
func (a *App) logger() *slog.Logger {
	if !a.G.Verbose {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return slog.New(redact.NewHandler(slog.NewTextHandler(a.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}), a.secrets()))
}

// newFakeProvider constructs the recorded-response provider. It is nil
// except in binaries built with the e2etest tag (see fake_e2e.go), so
// release builds contain no fake construction path.
var newFakeProvider func() (llm.Provider, error)

// provider constructs the configured LLM provider. Tests replace it via
// App.NewProvider.
func (a *App) provider() (llm.Provider, error) {
	name, model := a.Settings.LLM.Provider, a.Settings.LLM.Model
	if a.NewProvider != nil {
		return a.NewProvider(name, model)
	}
	if name == "fake" && newFakeProvider != nil {
		p, err := newFakeProvider()
		if err != nil {
			return nil, exitcode.Wrap(exitcode.Extraction, err)
		}
		return p, nil
	}
	p, err := llm.New(name, model, llm.Options{
		Timeout: a.Settings.LLM.Timeout.Std(),
		Env: func(k string) (string, bool) {
			v, ok := a.Env[k]
			return v, ok
		},
		Logger: a.logger(),
	})
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Extraction, err)
	}
	return p, nil
}

// extract implements `faultline extract` (§14).
func (a *App) extract(ctx context.Context, force, noCache bool) (*extract.Result, error) {
	in, err := a.validationInputs()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(a.Layout.Twin()); err == nil && !force {
		return nil, exitcode.Errorf(exitcode.Usage, "%s exists; it is expected to be hand-edited after extraction. Use --force to replace it (the old file is kept as %s)",
			a.Layout.Twin(), filepath.Base(a.Layout.TwinBak()))
	}
	p, err := a.provider()
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	o := extract.Options{
		Provider: p, ProviderName: a.Settings.LLM.Provider, Model: a.Settings.LLM.Model,
		Spec:              extract.Doc{Name: in.Spec.Name, Data: in.Spec.Data},
		MaxRepairAttempts: a.Settings.LLM.MaxRepairAttempts,
		MaxTokens:         extractMaxTokens,
		Validate:          validator(in),
		TwinPath:          a.Layout.Twin(), BakPath: a.Layout.TwinBak(), RejectedPath: a.Layout.TwinRejected(),
		CoveragePath: a.Layout.Coverage(), CacheDir: filepath.Join(a.Layout.Cache(), "extract"),
		Force: force, NoCache: noCache, Logger: a.logger(),
	}
	if in.Plan != nil {
		o.Plan = &extract.Doc{Name: in.Plan.Name, Data: in.Plan.Data}
	}
	res, err := extract.Run(ctx, o)
	if err != nil {
		return nil, a.scrub(err)
	}
	a.printExtractSummary(res)
	return res, nil
}

// validator adapts the §7 validator to extraction, rendering diagnostics
// as the text fed back to the LLM.
func validator(in validate.Inputs) extract.ValidateFunc {
	return func(t *ir.Twin, docs []extract.Doc) (errs, warns []string) {
		r := validate.Validate(t, in)
		for _, d := range r.Diagnostics {
			if d.Severity == expr.Error {
				errs = append(errs, d.String())
			} else {
				warns = append(warns, d.String())
			}
		}
		return errs, warns
	}
}

// scrub removes API keys from an error's message, keeping its exit code.
func (a *App) scrub(err error) error {
	msg := redact.String(err.Error(), a.secrets())
	if msg == err.Error() {
		return err
	}
	return exitcode.Wrap(exitcode.FromError(err), errors.New(msg))
}

func (a *App) printExtractSummary(res *extract.Result) {
	if a.G.Quiet {
		return
	}
	// Assumptions, warnings and headings come from model output or the
	// documents; scrub API keys from everything printed.
	w := redactWriter{w: a.Stderr, secrets: a.secrets()}
	src := "extracted"
	if res.CacheHit {
		src = "extracted (cached response)"
	}
	_, _ = fmt.Fprintf(w, "%s %s: %d action(s), %d invariant(s)", src, a.Layout.Twin(), len(res.Twin.Actions), len(res.Twin.Invariants))
	if res.Repairs > 0 {
		_, _ = fmt.Fprintf(w, " after %d repair(s)", res.Repairs)
	}
	_, _ = fmt.Fprintln(w)
	if res.BackedUp {
		_, _ = fmt.Fprintf(w, "previous twin saved to %s\n", a.Layout.TwinBak())
	}
	for _, warn := range res.Warnings {
		_, _ = fmt.Fprintf(w, "warning: %s\n", warn)
	}
	if n := len(res.Coverage.Assumptions); n > 0 {
		_, _ = fmt.Fprintf(w, "assumptions (%d):\n", n)
		for _, as := range res.Coverage.Assumptions {
			_, _ = fmt.Fprintf(w, "  - %s %v\n", as.Text, as.Refs)
		}
	}
	if n := len(res.Coverage.Uncovered); n > 0 {
		_, _ = fmt.Fprintf(w, "uncovered normative sections (%d):\n", n)
		for _, u := range res.Coverage.Uncovered {
			_, _ = fmt.Fprintf(w, "  - %s:%s %s\n", u.File, u.Lines, u.Heading)
		}
	}
	_, _ = fmt.Fprintf(w, "coverage written to %s; review and edit twin.yaml, then run `faultline validate`\n", a.Layout.Coverage())
}

// redactWriter scrubs secrets from each write.
type redactWriter struct {
	w       io.Writer
	secrets []string
}

func (r redactWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(r.w, redact.String(string(p), r.secrets)); err != nil {
		return 0, err
	}
	return len(p), nil
}
