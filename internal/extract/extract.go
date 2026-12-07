package extract

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/llm"
)

// ValidateFunc runs the §7 validator on a loaded IR, returning error and
// warning diagnostics as display strings. Only errors trigger repair.
type ValidateFunc func(t *ir.Twin, docs []Doc) (errs, warnings []string)

// Options configures one extraction.
type Options struct {
	Provider     llm.Provider
	ProviderName string
	Model        string
	// Spec is required; Plan is optional (nil Data means no plan). Names
	// are the paths as refs should use them.
	Spec Doc
	Plan *Doc
	// MaxRepairAttempts is llm.max_repair_attempts.
	MaxRepairAttempts int
	MaxTokens         int
	Validate          ValidateFunc
	// Output paths.
	TwinPath, BakPath, RejectedPath, CoveragePath, CacheDir string
	Force, NoCache                                          bool
	Logger                                                  *slog.Logger
}

// Result describes a successful extraction.
type Result struct {
	Twin      *ir.Twin
	YAML      []byte
	Coverage  Coverage
	Repairs   int
	CacheHit  bool
	Warnings  []string
	BackedUp  bool
	Responses int
}

// Coverage is .faultline/coverage.json (§14.4).
type Coverage struct {
	Assumptions []CoverageAssumption `json:"assumptions"`
	Uncovered   []UncoveredSection   `json:"uncovered"`
}

// CoverageAssumption is one assumption recorded by the LLM.
type CoverageAssumption struct {
	Text string   `json:"text"`
	Refs []string `json:"refs"`
}

// UncoveredSection is a normative section no IR ref points into.
type UncoveredSection struct {
	File    string `json:"file"`
	Heading string `json:"heading"`
	Lines   string `json:"lines"`
}

// Run performs extraction (§14.1-14.5). Errors carry exit codes: 2 when
// twin.yaml exists without Force, 3 for provider failures or an IR that
// still has errors after the repair attempts (the last candidate is then
// written to RejectedPath), 8 for I/O.
func Run(ctx context.Context, o Options) (*Result, error) {
	if fsutil.Exists(o.TwinPath) && !o.Force {
		return nil, exitcode.Errorf(exitcode.Usage, "%s exists; it is expected to be hand-edited after extraction. Use --force to replace it (the old file is kept as %s)", o.TwinPath, filepath.Base(o.BakPath))
	}
	logger := o.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	docs := []Doc{o.Spec}
	if o.Plan != nil {
		docs = append(docs, *o.Plan)
	}
	key := CacheKey(o.Spec, o.Plan, o.ProviderName, o.Model)
	res := &Result{}

	accept := func(candidate []byte) (*ir.Twin, []string, []string) {
		t, err := ir.Parse(candidate, ir.FormatJSON)
		if err != nil {
			return nil, diagnosticsOf(err), nil
		}
		setSources(t, o)
		errs, warns := o.Validate(t, docs)
		return t, errs, warns
	}

	var twin *ir.Twin
	var candidate []byte
	if !o.NoCache {
		if c := cacheGet(o.CacheDir, key); c != nil {
			if t, errs, warns := accept(c); len(errs) == 0 {
				twin, candidate, res.CacheHit, res.Warnings = t, c, true, warns
				logger.Debug("extraction cache hit", "op", "extract", "path", cachePath(o.CacheDir, key))
			}
		}
	}
	var diags []string
	for attempt := 0; twin == nil && attempt <= o.MaxRepairAttempts; attempt++ {
		req := llm.Request{
			System:     SystemPrompt(),
			User:       UserPrompt(docs),
			JSONSchema: Schema(),
			SchemaName: "twin_ir",
			MaxTokens:  o.MaxTokens,
		}
		if attempt > 0 {
			req.User = RepairPrompt(docs, candidate, diags)
			res.Repairs++
		}
		logger.Info("requesting IR", "op", "extract", "provider", o.ProviderName, "attempt", attempt+1)
		resp, err := o.Provider.Generate(ctx, req)
		res.Responses++
		if err != nil {
			return nil, exitcode.Wrap(exitcode.Extraction, fmt.Errorf("extract with %s: %w", o.ProviderName, err))
		}
		candidate = []byte(resp.Text)
		t, errs, warns := accept(candidate)
		if len(errs) == 0 {
			twin, res.Warnings = t, warns
			break
		}
		diags = errs
		logger.Info("candidate IR rejected", "op", "extract", "attempt", attempt+1, "errors", len(errs))
	}
	if twin == nil {
		if err := writeRejected(o.RejectedPath, candidate); err != nil {
			return nil, errors.Join(err, rejectErr(o, diags))
		}
		return nil, rejectErr(o, diags)
	}

	y, err := ir.Write(twin)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Internal, fmt.Errorf("write IR: %w", err))
	}
	// coverage.json is required output (§5.4, exit 8). It is staged first
	// so a write failure leaves the twin untouched, and published only once
	// the twin is installed.
	cov := ComputeCoverage(twin, docs)
	cb, _ := json.MarshalIndent(cov, "", "  ")
	covTmp, err := stageFile(o.CoveragePath, append(cb, '\n'))
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(covTmp) }()
	if err := installTwin(o, y, res); err != nil {
		return nil, err
	}
	if err := os.Rename(covTmp, o.CoveragePath); err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", o.CoveragePath, err))
	}
	// Cache and stale-file failures are only warnings (§5.4).
	if !o.NoCache && !res.CacheHit {
		if err := cachePut(o.CacheDir, key, o.ProviderName, o.Model, ir.WriteJSON(twin)); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("extraction cache not written: %v", err))
		}
	}
	// A rejected file from an earlier failed attempt is stale now.
	if err := os.Remove(o.RejectedPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		res.Warnings = append(res.Warnings, fmt.Sprintf("remove stale %s: %v", o.RejectedPath, err))
	}
	res.Twin, res.YAML, res.Coverage = twin, y, cov
	return res, nil
}

func rejectErr(o Options, diags []string) error {
	return exitcode.Errorf(exitcode.Extraction, "extracted IR still invalid after %d repair attempts (last candidate in %s):\n  %s",
		o.MaxRepairAttempts, o.RejectedPath, strings.Join(diags, "\n  "))
}

// writeRejected stores the last candidate: as YAML when it parses, else
// verbatim.
func writeRejected(path string, candidate []byte) error {
	out := candidate
	if t, err := ir.Parse(candidate, ir.FormatJSON); err == nil {
		if y, err := ir.Write(t); err == nil {
			out = y
		}
	} else {
		out = append([]byte("# Rejected extraction output (not valid IR JSON):\n# "), []byte(strings.ReplaceAll(string(candidate), "\n", "\n# "))...)
		out = append(out, '\n')
	}
	return fsutil.WriteFileAtomic(path, out, 0o644)
}

// setSources records the documents and their hashes in the IR, overriding
// whatever the LLM wrote (Faultline, not the model, knows the bytes).
func setSources(t *ir.Twin, o Options) {
	t.Sources.Spec = &ir.Source{Path: o.Spec.Name, SHA256: ir.HashBytes(o.Spec.Data)}
	t.Sources.Plan = nil
	if o.Plan != nil {
		t.Sources.Plan = &ir.Source{Path: o.Plan.Name, SHA256: ir.HashBytes(o.Plan.Data)}
	}
}

// diagnosticsOf flattens an IR load error into display strings.
func diagnosticsOf(err error) []string {
	var list ir.ErrorList
	if errors.As(err, &list) {
		out := make([]string, 0, len(list))
		for _, e := range list {
			out = append(out, e.Error())
		}
		return out
	}
	return []string{err.Error()}
}

// ComputeCoverage builds the coverage report: assumptions copied from the
// IR and uncovered normative sections of every document (§14.4).
func ComputeCoverage(t *ir.Twin, docs []Doc) Coverage {
	cov := Coverage{Assumptions: []CoverageAssumption{}, Uncovered: []UncoveredSection{}}
	for _, a := range t.Assumptions {
		refs := make([]string, len(a.Refs))
		for i, r := range a.Refs {
			refs[i] = r.String()
		}
		cov.Assumptions = append(cov.Assumptions, CoverageAssumption{Text: a.Text, Refs: refs})
	}
	names := make([]string, len(docs))
	for i, d := range docs {
		names[i] = d.Name
	}
	var refs []ir.Ref
	for _, r := range AllRefs(t) {
		if i := ResolveDoc(r.File, names); i >= 0 {
			r.File = names[i]
			refs = append(refs, r)
		}
	}
	for _, d := range docs {
		for _, s := range Uncovered(d.Name, d.Data, refs) {
			cov.Uncovered = append(cov.Uncovered, UncoveredSection{File: d.Name, Heading: s.Heading, Lines: fmt.Sprintf("%d-%d", s.Start, s.End)})
		}
	}
	sort.SliceStable(cov.Uncovered, func(i, j int) bool { return cov.Uncovered[i].File < cov.Uncovered[j].File })
	return cov
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// installTwin publishes twin.yaml. Without Force it never replaces a file,
// even one created while the provider was answering: the YAML is written to
// a temporary file and hard-linked into place, which fails if the target
// exists. With Force an existing file is first copied to BakPath.
func installTwin(o Options, y []byte, res *Result) error {
	if o.Force {
		if st, err := os.Stat(o.TwinPath); err == nil {
			old, err := os.ReadFile(o.TwinPath)
			if err != nil {
				return exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", o.TwinPath, err))
			}
			if err := fsutil.WriteFileAtomic(o.BakPath, old, st.Mode().Perm()); err != nil {
				return err
			}
			res.BackedUp = true
		}
		return fsutil.WriteFileAtomic(o.TwinPath, y, 0o644)
	}
	tmp, err := stageFile(o.TwinPath, y)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Link(tmp, o.TwinPath); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return exitcode.Errorf(exitcode.Usage, "%s appeared during extraction; not replacing it. Use --force to replace it (the old file is kept as %s)", o.TwinPath, filepath.Base(o.BakPath))
		}
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", o.TwinPath, err))
	}
	return nil
}

// stageFile writes data to a uniquely named temporary file beside path
// (mode 0644, synced) and returns its name. The caller publishes it with a
// rename or link and removes it afterwards.
func stageFile(path string, data []byte) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", exitcode.Wrap(exitcode.IO, fmt.Errorf("create %s: %w", dir, err))
	}
	// O_EXCL with mode 0644 so the process umask applies, as it would to
	// any file created normally.
	var f *os.File
	var tmp string
	var err error
	for range 100 {
		var rnd [8]byte
		_, _ = rand.Read(rnd[:])
		tmp = filepath.Join(dir, "."+filepath.Base(path)+".tmp-"+hex.EncodeToString(rnd[:]))
		f, err = os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return "", exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, err))
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return "", exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", path, werr))
	}
	return tmp, nil
}
