package freeze

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dshills/faultline/internal/exitcode"
)

// State is a staleness state (§11.3).
type State string

// Staleness states, in the order they are checked.
const (
	Fresh          State = "fresh"
	NotFrozen      State = "not_frozen"
	TwinChanged    State = "stale: twin changed"
	GeneratedEdit  State = "stale: generated code edited"
	DocumentsDrift State = "stale: documents changed"
)

// Status is the evaluated staleness of a project.
type Status struct {
	State State
	Lock  *Lock
	// Reasons lists every stale condition found (the first is State).
	Reasons []State
}

// Current describes the project as it is now.
type Current struct {
	LockPath      string
	IRSHA256      string // "" if twin.yaml is missing or unreadable
	GeneratedPath string
	// Root resolves relative document paths recorded in the lock (they are
	// relative to the project root); "" uses the working directory.
	Root string
}

// Evaluate computes the §11.3 status. Document hashes are compared against
// the paths recorded in the lock.
func Evaluate(c Current) (Status, error) {
	l, err := ReadLock(c.LockPath)
	if errors.Is(err, ErrNoLock) {
		return Status{State: NotFrozen, Reasons: []State{NotFrozen}}, nil
	}
	if err != nil {
		return Status{}, err
	}
	st := Status{Lock: l}
	if c.IRSHA256 != l.IRSHA256 {
		st.Reasons = append(st.Reasons, TwinChanged)
	}
	if b, err := os.ReadFile(c.GeneratedPath); err != nil || sha(b) != l.GeneratedSHA256 {
		st.Reasons = append(st.Reasons, GeneratedEdit)
	}
	docs := []FileHash{l.Spec}
	if l.Plan != nil {
		docs = append(docs, *l.Plan)
	}
	for _, d := range docs {
		p := d.Path
		if c.Root != "" && !filepath.IsAbs(p) {
			p = filepath.Join(c.Root, filepath.FromSlash(p))
		}
		b, err := os.ReadFile(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Status{}, exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", d.Path, err))
		}
		if err != nil || sha(b) != d.SHA256 { // a deleted document is drift
			st.Reasons = append(st.Reasons, DocumentsDrift)
			break
		}
	}
	st.State = Fresh
	if len(st.Reasons) > 0 {
		st.State = st.Reasons[0]
	}
	return st, nil
}

// Gate is the conform gate (§11.3): exit 5 for no lock, a changed twin, or
// edited generated code; document drift is a warning (returned non-empty)
// unless strict, which makes it exit 5 too.
func Gate(st Status, strict bool) (warning string, err error) {
	for _, r := range st.Reasons {
		switch r {
		case NotFrozen:
			return "", exitcode.Errorf(exitcode.FreezeState, "no lock: run `faultline freeze` first")
		case TwinChanged, GeneratedEdit:
			return "", exitcode.Errorf(exitcode.FreezeState, "twin is %s; re-run `faultline freeze`", r)
		case DocumentsDrift:
			if strict {
				return "", exitcode.Errorf(exitcode.FreezeState, "%s since freeze (--strict)", r)
			}
			warning = string(r) + " since freeze"
		}
	}
	return warning, nil
}
