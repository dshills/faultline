package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dshills/faultline/internal/corpus"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/internal/report"
)

// The CLI never links the generated model, so it has no twinrt.Schema to
// decode trace events with. Corpus traces therefore travel as raw JSON:
// the CLI reads files and passes them to the harness inline, and the
// harness returns new traces in their canonical encoding
// (twinrt.MarshalTrace), from which the CLI derives the corpus ID exactly
// as twinrt.TraceID does and writes the file exactly as corpus.Write does.

// corpusFile is one corpus trace passed to the harness.
type corpusFile struct {
	ID    string          `json:"id"`
	Trace json.RawMessage `json:"trace"`
}

// loadCorpusFiles reads the corpus traces of the given kind (sorted by
// file name). Files that cannot be read or are not JSON are returned as
// report entries with disposition "unsupported" instead of being passed on.
// A corpus directory that cannot be listed is reported as a warning (the
// run proceeds without corpus replay); only writes are exit-8 failures.
func (a *App) loadCorpusFiles(kind corpus.Kind) ([]corpusFile, []report.CorpusEntry, []string) {
	dir := a.Layout.Corpus()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		w := fmt.Sprintf("corpus not replayed: read corpus dir %s: %v", dir, err)
		if !a.G.Quiet {
			_, _ = fmt.Fprintf(a.Stderr, "warning: %s\n", w)
		}
		return nil, nil, []string{w}
	}
	var names []string
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), corpus.Suffix) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var (
		files []corpusFile
		bad   []report.CorpusEntry
	)
	for _, n := range names {
		id := strings.TrimSuffix(n, corpus.Suffix)
		div := strings.HasPrefix(id, "divergence-")
		if (kind == corpus.Counterexamples && div) || (kind == corpus.Divergences && !div) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, n))
		switch {
		case err != nil:
			bad = append(bad, report.CorpusEntry{ID: id, Disposition: string(corpus.Unsupported), Detail: err.Error()})
		case !json.Valid(data):
			bad = append(bad, report.CorpusEntry{ID: id, Disposition: string(corpus.Unsupported), Detail: "not valid JSON"})
		default:
			var buf bytes.Buffer
			_ = json.Compact(&buf, data)
			files = append(files, corpusFile{ID: id, Trace: buf.Bytes()})
		}
	}
	return files, bad, nil
}

// traceID returns the corpus ID of a canonical trace encoding (§11.2,
// §12.4), matching twinrt.TraceID.
func traceID(canonical []byte, divergence bool) string {
	sum := sha256.Sum256(canonical)
	id := hex.EncodeToString(sum[:])[:12]
	if divergence {
		id = "divergence-" + id
	}
	return id
}

// writeCorpusTrace stores a canonical trace as .faultline/corpus/<id>.trace.json
// (indented, like corpus.Write) unless that file already exists. It returns
// the project-relative path. Failures are exit 8.
func (a *App) writeCorpusTrace(canonical json.RawMessage, divergence bool) (string, error) {
	dir := a.Layout.Corpus()
	id := traceID(canonical, divergence)
	path := filepath.Join(dir, id+corpus.Suffix)
	rel := a.rel(path)
	if fsutil.Exists(path) {
		return rel, nil
	}
	var out bytes.Buffer
	if err := json.Indent(&out, canonical, "", "  "); err != nil {
		return "", internalErr(fmt.Errorf("trace from harness: %w", err))
	}
	out.WriteByte('\n')
	ioErr := func(err error) error {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("write corpus trace %s: %w", path, err))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", ioErr(err)
	}
	// Publish without replacing: a concurrent writer of the same ID wins.
	tmp, err := os.CreateTemp(dir, ".trace-*")
	if err != nil {
		return "", ioErr(err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(out.Bytes()); err != nil {
		_ = tmp.Close()
		return "", ioErr(err)
	}
	if err := tmp.Close(); err != nil {
		return "", ioErr(err)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", ioErr(err)
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", ioErr(err)
	}
	return rel, nil
}

// readTraceArg reads a trace file named on the command line: an absolute
// path, a path relative to the working directory, or one relative to the
// project root (the form printed in reports). Unreadable or non-JSON files
// are usage errors.
func (a *App) readTraceArg(arg string) (string, json.RawMessage, error) {
	cands := []string{arg}
	if !filepath.IsAbs(arg) {
		cands = append(cands, a.Layout.Abs(arg))
	}
	var firstErr error
	for _, p := range cands {
		data, err := os.ReadFile(p)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !json.Valid(data) {
			return "", nil, exitcode.Errorf(exitcode.Usage, "trace %s is not valid JSON", p)
		}
		var buf bytes.Buffer
		_ = json.Compact(&buf, data)
		return p, buf.Bytes(), nil
	}
	return "", nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("read trace: %w", firstErr))
}
