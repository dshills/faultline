// Package corpus reads and writes the regression corpus in
// .faultline/corpus (SPEC.md §11.2): one <id>.trace.json file per shrunk
// counterexample or conformance divergence.
package corpus

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/twinrt"
)

// Disposition is the outcome of replaying one corpus trace.
type Disposition string

// Dispositions reported per corpus trace.
const (
	Pass        Disposition = "pass"
	Fail        Disposition = "fail"
	Obsolete    Disposition = "obsolete"
	Unsupported Disposition = "unsupported"
)

// Suffix is the file-name suffix of corpus traces.
const Suffix = ".trace.json"

// Entry is one corpus file. Trace is valid only when Err is nil. Obsolete
// entries name events the current twin no longer has; Err explains why.
type Entry struct {
	ID       string
	Path     string
	Trace    twinrt.Trace
	Obsolete bool
	Err      error
}

// Kind selects which traces Load returns.
type Kind int

// Load filters.
const (
	Counterexamples Kind = iota // run replays only these (§11.2)
	Divergences                 // conform replays these as well
	All
)

// Write stores t under dir as <id>.trace.json unless a file with that ID
// already exists (deduplication by content ID). It returns the ID and
// whether a new file was written.
func Write(dir string, t twinrt.Trace) (string, bool, error) {
	id, err := twinrt.TraceID(t)
	if err != nil {
		return "", false, exitcode.Wrap(exitcode.Internal, err)
	}
	path := filepath.Join(dir, id+Suffix)
	if fsutil.Exists(path) {
		return id, false, nil
	}
	b, err := twinrt.MarshalTraceIndent(t)
	if err != nil {
		return "", false, exitcode.Wrap(exitcode.Internal, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, exitcode.Wrap(exitcode.IO, fmt.Errorf("create corpus dir %s: %w", dir, err))
	}
	// Publish without replacing: write a temp file, then hard-link it into
	// place; the link fails if another writer created the entry first.
	tmp, err := os.CreateTemp(dir, ".trace-*")
	if err != nil {
		return "", false, exitcode.Wrap(exitcode.IO, fmt.Errorf("write corpus trace %s: %w", path, err))
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return "", false, exitcode.Wrap(exitcode.IO, fmt.Errorf("write corpus trace %s: %w", path, err))
	}
	if err := tmp.Close(); err != nil {
		return "", false, exitcode.Wrap(exitcode.IO, fmt.Errorf("write corpus trace %s: %w", path, err))
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", false, exitcode.Wrap(exitcode.IO, fmt.Errorf("write corpus trace %s: %w", path, err))
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return id, false, nil
		}
		return "", false, exitcode.Wrap(exitcode.IO, fmt.Errorf("write corpus trace %s: %w", path, err))
	}
	return id, true, nil
}

// Load reads every trace in dir (sorted by file name) against schema s.
// A missing dir is an empty corpus. Traces that no longer fit the schema
// are returned with Obsolete set; unreadable or malformed files are
// returned with Err set and Obsolete false. Only the I/O error of listing
// the directory itself is returned as an error.
func Load(dir string, s *twinrt.Schema, kind Kind) ([]Entry, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("read corpus dir %s: %w", dir, err))
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), Suffix) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []Entry
	for _, name := range names {
		id := strings.TrimSuffix(name, Suffix)
		div := strings.HasPrefix(id, "divergence-")
		if (kind == Counterexamples && div) || (kind == Divergences && !div) {
			continue
		}
		path := filepath.Join(dir, name)
		ent := Entry{ID: id, Path: path}
		data, err := os.ReadFile(path)
		if err != nil {
			ent.Err = exitcode.Wrap(exitcode.IO, fmt.Errorf("read corpus trace %s: %w", path, err))
			out = append(out, ent)
			continue
		}
		t, err := twinrt.UnmarshalTrace(s, data)
		switch {
		case errors.Is(err, twinrt.ErrTraceObsolete):
			ent.Obsolete = true
			ent.Err = err
		case err != nil:
			ent.Err = fmt.Errorf("corpus trace %s: %w", path, err)
		default:
			// The file name prefix and the decoded kind must agree.
			if (t.Kind == twinrt.TraceDivergence) != div {
				ent.Err = fmt.Errorf("corpus trace %s: kind %q does not match its file name", path, t.Kind)
			} else {
				ent.Trace = t
			}
		}
		out = append(out, ent)
	}
	return out, nil
}
