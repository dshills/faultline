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

// LastRun is .faultline/cache/last-run.json: the summary of the most recent
// `run`, written by run and consumed by freeze (§11.1 conditions 2-3).
type LastRun struct {
	FaultlineVersion string   `json:"faultline_version"`
	TwinrtVersion    string   `json:"twinrt_version"`
	IRSHA256         string   `json:"ir_sha256"`
	GeneratedSHA256  string   `json:"generated_sha256"`
	Mode             string   `json:"mode"`
	Seed             uint64   `json:"seed"`
	Runs             int      `json:"runs"`
	Depth            int      `json:"depth"`
	Faults           []string `json:"faults"`
	Result           string   `json:"result"`
	RunsCompleted    int      `json:"runs_completed"`
	Complete         bool     `json:"complete"`
	Violations       int      `json:"violations"`
}

// ErrNoLastRun reports that no run has been recorded.
var ErrNoLastRun = errors.New("no recorded run")

// ReadLastRun reads the last-run record.
func ReadLastRun(path string) (*LastRun, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, ErrNoLastRun)
	}
	if err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", path, err))
	}
	var r LastRun
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &r, nil
}

// WriteLastRun writes the record atomically.
func WriteLastRun(path string, r *LastRun) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return exitcode.Wrap(exitcode.Internal, err)
	}
	return fsutil.WriteFileAtomic(path, append(b, '\n'), 0o644)
}
