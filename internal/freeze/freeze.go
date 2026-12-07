package freeze

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/dshills/faultline/internal/exitcode"
)

// Inputs gathers everything freeze checks. Validation and code generation
// are passed in as functions so this package does not depend on them.
type Inputs struct {
	// IRSHA256 is the hash of the current twin.yaml (after validation).
	IRSHA256 string
	// Validate reports IR validation errors (§11.1 condition 1).
	Validate func() error
	// Generate returns the generated twin source codegen produces from the
	// current IR with this Faultline version (condition 3).
	Generate func() ([]byte, error)
	// GeneratedPath is the on-disk generated file.
	GeneratedPath string
	// LastRunPath is .faultline/cache/last-run.json.
	LastRunPath string
	// MinRuns is freeze.min_runs.
	MinRuns int
	// Spec and Plan are the current document paths (Plan empty if none);
	// SourceSpecSHA/SourcePlanSHA are the hashes recorded in twin.yaml
	// sources ("" if absent).
	SpecPath, PlanPath           string
	SourceSpecSHA, SourcePlanSHA string
	// AcceptDrift is --accept-drift.
	AcceptDrift bool
	// Versions recorded in the lock.
	FaultlineVersion, TwinrtVersion string
	// Observe is the IR observe set.
	Observe []string
	// Now returns the freeze time (frozen_at).
	Now func() time.Time
}

// Freeze checks the §11.1 preconditions in order and returns the lock to
// write. Every failure is exit 5 naming the failing condition.
func Freeze(in Inputs) (*Lock, error) {
	fail := func(cond int, format string, args ...any) error {
		return exitcode.Errorf(exitcode.FreezeState, "freeze refused (condition %d): %s", cond, fmt.Sprintf(format, args...))
	}
	// 1. twin.yaml validates.
	if err := in.Validate(); err != nil {
		return nil, fail(1, "twin.yaml does not validate: %v", err)
	}
	// 2. A passing run for the current IR.
	lr, err := ReadLastRun(in.LastRunPath)
	if errors.Is(err, ErrNoLastRun) {
		return nil, fail(2, "no recorded run; run `faultline run` first")
	}
	if err != nil {
		return nil, fail(2, "%v", err)
	}
	if lr.IRSHA256 != in.IRSHA256 {
		return nil, fail(2, "the last run was for a different twin (ir %s, current %s); run `faultline run` again", short(lr.IRSHA256), short(in.IRSHA256))
	}
	if lr.FaultlineVersion != in.FaultlineVersion || lr.TwinrtVersion != in.TwinrtVersion {
		return nil, fail(2, "the last run was made by faultline %s / twinrt %s, not the current %s / %s; run `faultline run` again",
			lr.FaultlineVersion, lr.TwinrtVersion, in.FaultlineVersion, in.TwinrtVersion)
	}
	if lr.Violations > 0 || (lr.Result != "pass" && lr.Result != "budget_exhausted") {
		return nil, fail(2, "the last run did not pass (result %s)", lr.Result)
	}
	switch lr.Mode {
	case "exhaustive":
		if !lr.Complete {
			return nil, fail(2, "the last exhaustive run was not complete")
		}
	case "random", "swarm":
		if lr.RunsCompleted < in.MinRuns {
			return nil, fail(2, "the last run completed %d runs; freeze.min_runs is %d", lr.RunsCompleted, in.MinRuns)
		}
	default:
		return nil, fail(2, "the last-run record has unknown mode %q", lr.Mode)
	}
	// 3. Generated file not hand-edited, and the run used it.
	want, err := in.Generate()
	if err != nil {
		return nil, fail(3, "code generation failed: %v", err)
	}
	have, err := os.ReadFile(in.GeneratedPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fail(3, "generated file %s is missing; run `faultline compile`", in.GeneratedPath)
	}
	if err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", in.GeneratedPath, err))
	}
	if string(have) != string(want) {
		return nil, fail(3, "generated file %s differs from what codegen produces (hand-edited?); run `faultline compile`", in.GeneratedPath)
	}
	genSHA := sha(have)
	if lr.GeneratedSHA256 != genSHA {
		return nil, fail(3, "the last run used a different generated twin; run `faultline run` again")
	}
	// 4. Document hashes match sources unless --accept-drift.
	specSHA, err := fileSHA(in.SpecPath)
	if err != nil {
		return nil, err
	}
	planSHA := ""
	if in.PlanPath != "" {
		if planSHA, err = fileSHA(in.PlanPath); err != nil {
			return nil, err
		}
	}
	// A plan recorded in sources but no longer configured is drift too.
	drift := specSHA != in.SourceSpecSHA || planSHA != in.SourcePlanSHA
	if drift && !in.AcceptDrift {
		return nil, fail(4, "spec or plan changed since the twin was extracted or reviewed; re-run `faultline extract` or pass --accept-drift")
	}
	l := &Lock{
		LockVersion:      LockVersion,
		FrozenAt:         in.Now().UTC().Format(time.RFC3339),
		FaultlineVersion: in.FaultlineVersion,
		TwinrtVersion:    in.TwinrtVersion,
		IRSHA256:         in.IRSHA256,
		GeneratedSHA256:  genSHA,
		Spec:             FileHash{Path: in.SpecPath, SHA256: specSHA},
		AcceptedDrift:    drift && in.AcceptDrift,
		Evidence: Evidence{
			Mode: lr.Mode, Seed: lr.Seed, Runs: lr.RunsCompleted, Depth: lr.Depth,
			Faults: append([]string{}, lr.Faults...),
		},
		Observe: append([]string{}, in.Observe...),
	}
	if in.PlanPath != "" {
		l.Plan = &FileHash{Path: in.PlanPath, SHA256: planSHA}
	}
	return l, nil
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fileSHA hashes a document; a missing document is a usage error.
func fileSHA(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", exitcode.Errorf(exitcode.Usage, "document %s not found", path)
	}
	if err != nil {
		return "", exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", path, err))
	}
	return sha(b), nil
}

// FileSHA returns the sha256 of a file's bytes (exported for callers that
// need the same hashing).
func FileSHA(path string) (string, error) { return fileSHA(path) }

func short(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}
