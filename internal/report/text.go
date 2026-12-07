package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// TextOptions controls the text renderer.
type TextOptions struct {
	Color bool
}

const (
	red   = "\x1b[31m"
	green = "\x1b[32m"
	bold  = "\x1b[1m"
	reset = "\x1b[0m"
)

// eventColWidth is the width of the event column (§15.1 layout).
const eventColWidth = 46

// Text renders r in the §15.1 format: a summary line, then one block per
// violation with the step table and refs.
func Text(r Report, o TextOptions) string {
	var b strings.Builder
	paint := func(code, s string) string {
		if o.Color {
			return code + s + reset
		}
		return s
	}
	irShort := r.Twin.IRSHA256
	if len(irShort) > 8 {
		irShort = irShort[:8]
	}
	ctx := fmt.Sprintf("mode %s   twin %s (ir %s)", r.Mode, r.Twin.Name, irShort)

	if len(r.Violations) == 0 {
		switch r.Result {
		case "pass":
			fmt.Fprintf(&b, "%s  %s\n", paint(green+bold, "PASS"), passSummary(r))
		case "budget_exhausted":
			fmt.Fprintf(&b, "%s  timeout reached before all runs completed; no violation found (%s)\n", paint(bold, "BUDGET EXHAUSTED"), passSummary(r))
		case "incomplete":
			fmt.Fprintf(&b, "%s  exhaustive exploration stopped (%s); no violation found\n", paint(bold, "INCOMPLETE"), r.StopReason)
		case "error":
			fmt.Fprintf(&b, "%s  %s\n", paint(red+bold, "ERROR"), r.Error)
		default:
			fmt.Fprintf(&b, "%s\n", strings.ToUpper(r.Result))
		}
		fmt.Fprintf(&b, "      seed %d   %s\n", r.Seed, ctx)
	}
	for i, v := range r.Violations {
		if i > 0 {
			b.WriteByte('\n')
		}
		writeViolation(&b, r, v, ctx, paint)
	}
	if fails := corpusFails(r.Corpus); len(fails) > 0 {
		fmt.Fprintf(&b, "\n%s  corpus traces still fail: %s\n", paint(red+bold, "FAIL"), strings.Join(fails, ", "))
	}
	if n := len(r.Corpus); n > 0 {
		fmt.Fprintf(&b, "\n  Corpus     %s\n", corpusSummary(r.Corpus))
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "\n  warning: %s\n", w)
	}
	return b.String()
}

func passSummary(r Report) string {
	var st struct {
		RunsCompleted int   `json:"runs_completed"`
		StatesChecked int64 `json:"states_checked"`
	}
	_ = json.Unmarshal(r.Stats, &st)
	if r.Mode == "exhaustive" {
		return fmt.Sprintf("%d states checked, no violations", st.StatesChecked)
	}
	return fmt.Sprintf("%d runs, %d states checked, no violations", st.RunsCompleted, st.StatesChecked)
}

func writeViolation(b *strings.Builder, r Report, v Violation, ctx string, paint func(string, string) string) {
	what := v.Kind
	switch v.Kind {
	case "invariant":
		what = "invariant " + v.Invariant + " violated"
	case "deadlock":
		what = "deadlock"
	case "model_error":
		what = "model error " + v.Invariant
	case "fail":
		what = v.Invariant + " executed fail"
	}
	shrunk := ""
	if v.OriginalLength != v.Length {
		shrunk = fmt.Sprintf(" (shrunk from %d)", v.OriginalLength)
	}
	fmt.Fprintf(b, "%s  %s after %d %s%s\n", paint(red+bold, "FAIL"), what, v.Length, plural(v.Length, "event"), shrunk)
	where := ""
	if v.Seed != nil {
		where += fmt.Sprintf("seed %d ", *v.Seed)
	} else {
		where += fmt.Sprintf("seed %d ", r.Seed)
	}
	if v.Run != nil {
		where += fmt.Sprintf("run %d", *v.Run)
	}
	fmt.Fprintf(b, "      %s   %s\n\n", strings.TrimSpace(where), ctx)

	fmt.Fprintf(b, "  #  %-*s%s\n", eventColWidth, "event", "changed state")
	b.WriteString("  0  (init)\n")
	for _, s := range v.Steps {
		ev := EventText(s.Event)
		changes := make([]string, 0, len(s.Diff))
		for _, c := range s.Diff {
			changes = append(changes, fmt.Sprintf("%s: %s → %s", c.Path, ValueText(c.Before), ValueText(c.After)))
		}
		first := ""
		rest := changes
		// An event wider than its column gets a line of its own, and its
		// changes start on the next line, aligned with the column.
		if len(changes) > 0 && utf8.RuneCountInString(ev) < eventColWidth {
			first, rest = changes[0], changes[1:]
		}
		line := fmt.Sprintf("  %-3d%-*s%s", s.Index, eventColWidth, ev, first)
		b.WriteString(strings.TrimRight(line, " ") + "\n")
		for _, c := range rest {
			fmt.Fprintf(b, "%s%s\n", strings.Repeat(" ", 5+eventColWidth), c)
		}
	}
	fmt.Fprintf(b, "     %s %s\n", paint(red, "✗"), v.Invariant)
	for _, d := range v.Details {
		fmt.Fprintf(b, "         %s\n", d)
	}
	b.WriteByte('\n')
	label := "Invariant"
	if v.Kind != "invariant" {
		label = "Failure"
	}
	fmt.Fprintf(b, "  %-10s %s   %s\n", label, v.Invariant, strings.Join(v.Refs, " "))
	if len(v.ActionRefs) > 0 {
		parts := make([]string, 0, len(v.ActionRefs))
		for _, a := range v.ActionRefs {
			parts = append(parts, strings.TrimSpace(a.Name+" "+strings.Join(a.Refs, " ")))
		}
		fmt.Fprintf(b, "  %-10s %s\n", "Actions", strings.Join(parts, " · "))
	}
	fmt.Fprintf(b, "  %-10s %s\n", "Minimal", yesNo(v.Minimal))
	if v.TraceFile != "" {
		fmt.Fprintf(b, "  %-10s faultline replay %s\n", "Replay", v.TraceFile)
	}
}

func plural(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func corpusFails(c []CorpusEntry) []string {
	var out []string
	for _, e := range c {
		if e.Disposition == "fail" {
			out = append(out, e.ID)
		}
	}
	return out
}

func corpusSummary(c []CorpusEntry) string {
	counts := map[string]int{}
	for _, e := range c {
		counts[e.Disposition]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
	}
	return strings.Join(parts, ", ")
}

// eventView is the subset of the §15.3 event encoding the renderer needs.
type eventView struct {
	Type     string                     `json:"type"`
	Instance *string                    `json:"instance"`
	Action   string                     `json:"action"`
	Params   map[string]json.RawMessage `json:"params"`
	Message  *struct {
		Channel  string `json:"channel"`
		Sender   string `json:"sender"`
		Dest     string `json:"dest"`
		Position int    `json:"position"`
	} `json:"message"`
	Choices []json.RawMessage `json:"choices"`
	Cut     int               `json:"cut"`
}

// EventText renders a §15.3 event for the step table, e.g.
// "server#0  Pay(id=0)  [partial cut 1]". Params are shown in name order
// (the JSON object carries no declaration order).
func EventText(raw json.RawMessage) string {
	var e eventView
	if err := json.Unmarshal(raw, &e); err != nil {
		return string(raw)
	}
	inst := ""
	if e.Instance != nil {
		inst = *e.Instance + "  "
	}
	call := func() string {
		names := make([]string, 0, len(e.Params))
		for k := range e.Params {
			names = append(names, k)
		}
		sort.Strings(names)
		args := make([]string, len(names))
		for i, k := range names {
			args[i] = k + "=" + ValueText(e.Params[k])
		}
		s := e.Action + "(" + strings.Join(args, ", ") + ")"
		if len(e.Choices) > 0 {
			cs := make([]string, len(e.Choices))
			for i, c := range e.Choices {
				cs[i] = ValueText(c)
			}
			s += " choose[" + strings.Join(cs, ", ") + "]"
		}
		return s
	}
	msg := func() string {
		if e.Message == nil {
			return ""
		}
		return fmt.Sprintf("%s %s→%s @%d", e.Message.Channel, e.Message.Sender, e.Message.Dest, e.Message.Position)
	}
	switch e.Type {
	case "action":
		s := inst + call()
		if m := msg(); m != "" {
			s += "  <- " + m
		}
		return s
	case "partial":
		return fmt.Sprintf("%s%s  [partial cut %d]", inst, call(), e.Cut)
	case "guard_error":
		return inst + call() + "  [guard error]"
	case "crash", "restart":
		s := inst + "[" + e.Type + "]"
		if len(e.Choices) > 0 {
			cs := make([]string, len(e.Choices))
			for i, c := range e.Choices {
				cs[i] = ValueText(c)
			}
			s += " choose[" + strings.Join(cs, ", ") + "]"
		}
		return s
	case "global_crash":
		return "[global crash]"
	case "drop", "duplicate", "reorder":
		return "[" + e.Type + "] " + msg()
	}
	return string(raw)
}

// ValueText renders a §15.3 JSON value compactly for humans: strings
// (enum members, refs) unquoted, null as none, everything else as compact
// JSON.
func ValueText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "none"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return string(raw)
	}
	return buf.String()
}
