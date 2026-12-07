// Package freeze implements `faultline freeze` (SPEC.md §11.1), the lock
// file, the last-run record it consumes, and the staleness rules shared by
// `status` and `conform` (§11.3).
package freeze

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
)

// LockVersion is the lock file format version.
const LockVersion = 1

// FileHash records a document path and its sha256.
type FileHash struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Evidence is the passing run a freeze was based on.
type Evidence struct {
	Mode   string   `json:"mode"`
	Seed   uint64   `json:"seed"`
	Runs   int      `json:"runs"`
	Depth  int      `json:"depth"`
	Faults []string `json:"faults"`
}

// Lock is .faultline/faultline.lock (§11.1). Field order is the file order.
type Lock struct {
	LockVersion      int       `json:"lock_version"`
	FrozenAt         string    `json:"frozen_at"`
	FaultlineVersion string    `json:"faultline_version"`
	TwinrtVersion    string    `json:"twinrt_version"`
	IRSHA256         string    `json:"ir_sha256"`
	GeneratedSHA256  string    `json:"generated_sha256"`
	Spec             FileHash  `json:"spec"`
	Plan             *FileHash `json:"plan"`
	AcceptedDrift    bool      `json:"accepted_drift"`
	Evidence         Evidence  `json:"evidence"`
	Observe          []string  `json:"observe"`
}

// ErrNoLock reports a missing lock file.
var ErrNoLock = errors.New("no lock file")

// ReadLock reads and validates a lock file. A missing file returns an
// error wrapping ErrNoLock.
func ReadLock(path string) (*Lock, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read lock %s: %w", path, ErrNoLock)
	}
	if err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("read lock %s: %w", path, err))
	}
	var l Lock
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return nil, exitcode.Errorf(exitcode.FreezeState, "parse lock %s: %v", path, err)
	}
	if l.LockVersion != LockVersion {
		return nil, exitcode.Errorf(exitcode.FreezeState, "lock %s: unsupported lock_version %d", path, l.LockVersion)
	}
	switch {
	case l.IRSHA256 == "" || l.GeneratedSHA256 == "":
		return nil, exitcode.Errorf(exitcode.FreezeState, "lock %s: missing ir_sha256 or generated_sha256", path)
	case l.Spec.Path == "" || l.Spec.SHA256 == "" || (l.Plan != nil && (l.Plan.Path == "" || l.Plan.SHA256 == "")):
		return nil, exitcode.Errorf(exitcode.FreezeState, "lock %s: missing document path or hash", path)
	case l.FaultlineVersion == "" || l.TwinrtVersion == "" || l.FrozenAt == "":
		return nil, exitcode.Errorf(exitcode.FreezeState, "lock %s: missing version or frozen_at", path)
	case l.Evidence.Mode == "":
		return nil, exitcode.Errorf(exitcode.FreezeState, "lock %s: missing evidence", path)
	}
	return &l, nil
}

// WriteLock writes l atomically as indented JSON.
func WriteLock(path string, l *Lock) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return exitcode.Wrap(exitcode.Internal, err)
	}
	return fsutil.WriteFileAtomic(path, append(b, '\n'), 0o644)
}
