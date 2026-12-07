// Package report defines the run report (SPEC.md §15.2) and renders it as
// JSON or as the §15.1 text format.
package report

import (
	"encoding/json"
)

// Twin identifies the twin a report is about.
type Twin struct {
	Name     string `json:"name"`
	IRSHA256 string `json:"ir_sha256"`
}

// Change is one changed state path at a step; values are §15.3 JSON.
type Change struct {
	Path   string          `json:"path"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

// Step is one event of a (shrunk) counterexample with its state changes.
type Step struct {
	Index int             `json:"index"`
	Event json.RawMessage `json:"event"`
	Diff  []Change        `json:"diff"`
}

// Violation is one reported failure (§15.2).
type Violation struct {
	Invariant      string   `json:"invariant"`
	Kind           string   `json:"kind"`
	Run            *int     `json:"run,omitempty"`
	Seed           *uint64  `json:"seed,omitempty"`
	OriginalLength int      `json:"original_length"`
	Length         int      `json:"length"`
	Minimal        bool     `json:"minimal"`
	TraceFile      string   `json:"trace_file,omitempty"`
	Steps          []Step   `json:"steps"`
	Refs           []string `json:"refs"`
	// Details are the violation detail lines shown under the failing step
	// (e.g. the values that made the invariant false).
	Details []string `json:"details,omitempty"`
	// ActionRefs maps each action in the trace to its refs, for the text
	// "Actions" line; not part of the JSON report.
	ActionRefs []NamedRefs `json:"-"`
}

// NamedRefs pairs a name with its source refs.
type NamedRefs struct {
	Name string
	Refs []string
}

// CorpusEntry is one corpus trace disposition (§11.2).
type CorpusEntry struct {
	ID          string   `json:"id"`
	Disposition string   `json:"disposition"`
	Violations  []string `json:"violations,omitempty"`
	Detail      string   `json:"detail,omitempty"`
}

// Report is the §15.2 JSON report. Config, Stats and Coverage are passed
// through from the harness exploration report.
type Report struct {
	FaultlineVersion string          `json:"faultline_version"`
	Command          string          `json:"command"`
	Twin             Twin            `json:"twin"`
	Config           json.RawMessage `json:"config"`
	Result           string          `json:"result"`
	Complete         *bool           `json:"complete,omitempty"`
	StopReason       string          `json:"stop_reason,omitempty"`
	Stats            json.RawMessage `json:"stats"`
	Coverage         json.RawMessage `json:"coverage"`
	Violations       []Violation     `json:"violations"`
	Corpus           []CorpusEntry   `json:"corpus,omitempty"`
	Warnings         []string        `json:"warnings"`
	Error            string          `json:"error,omitempty"`
	ExitCode         int             `json:"exit_code"`

	// Text-only context.
	Mode string `json:"-"`
	Seed uint64 `json:"-"`
}

// JSON renders r as indented JSON with a trailing newline.
func JSON(r Report) ([]byte, error) {
	if r.Violations == nil {
		r.Violations = []Violation{}
	}
	if r.Warnings == nil {
		r.Warnings = []string{}
	}
	// Normalize nil collections to [] on copies, never mutating the
	// caller's report.
	vs := make([]Violation, len(r.Violations))
	for i, v := range r.Violations {
		steps := make([]Step, len(v.Steps))
		for k, st := range v.Steps {
			if st.Diff == nil {
				st.Diff = []Change{}
			}
			steps[k] = st
		}
		v.Steps = steps
		if v.Refs == nil {
			v.Refs = []string{}
		}
		vs[i] = v
	}
	r.Violations = vs
	for _, f := range []*json.RawMessage{&r.Config, &r.Stats, &r.Coverage} {
		if len(*f) == 0 {
			*f = json.RawMessage("{}")
		}
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
