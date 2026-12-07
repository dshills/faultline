package shrink

import (
	"errors"
	"slices"

	"github.com/dshills/faultline/twinrt"
)

// DefaultMaxReplays is the replay budget of one shrink session (§9).
const DefaultMaxReplays = 10000

// maxCandidatesPerValue bounds how many smaller values parameter
// simplification tries for one param or choice before moving on, so one
// large domain cannot consume the whole budget.
const maxCandidatesPerValue = 64

// Options controls Shrink.
type Options struct {
	// MaxReplays is the replay budget; 0 means DefaultMaxReplays.
	MaxReplays int
	// Exhaustive marks a counterexample from exhaustive mode: it is already
	// shortest, so only steps 2-4 run (§9).
	Exhaustive bool
	// Abort, if non-nil, stops shrinking early (the best trace so far is
	// returned with Minimal false).
	Abort *twinrt.AbortFlag
	// Oracle, if non-nil, replaces twin replay as the test of whether a
	// candidate event list reproduces the failure being shrunk; conformance
	// uses it to shrink divergences against the implementation (§12.4).
	// See Oracle. When it is set, the input trace's events are used as
	// given (no normalizing replay) and t.Violation is not consulted.
	Oracle Oracle
}

// Oracle decides whether candidate events reproduce the failure being
// shrunk. It returns ok == false if the candidate is invalid or does not
// reproduce; otherwise n is the length of the reproducing prefix, i.e. the
// number of events up to and including the step where the failure is first
// observed (0 < n <= len(events)). A non-nil error (other than
// twinrt.ErrAborted) stops the session, and Shrink returns it.
type Oracle func(events []twinrt.Event) (n int, ok bool, err error)

// Result is the outcome of Shrink.
type Result struct {
	Trace       twinrt.Trace
	Minimal     bool
	OriginalLen int
	ShrunkLen   int
	Replays     int
}

// ErrNotReproducing is returned when the input trace is invalid or does not
// reproduce its own violation.
var ErrNotReproducing = errors.New("shrink: input trace does not reproduce its violation")

// shrinker holds one session's state.
type shrinker struct {
	m       twinrt.Model
	schema  twinrt.Schema
	base    twinrt.Trace
	opts    Options
	max     int
	replays int
	cache   map[string]int // event-list key -> reproducing length (0 = fails)
	err     error          // first unexpected replay error; stops the session
}

// Shrink minimizes t against m (§9). The returned trace is valid and
// reproduces t.Violation. Minimal is true when the loop ended because a
// full pass made no change (the result is then 1-minimal); false when the
// replay budget ran out or Abort was set.
func Shrink(m twinrt.Model, t twinrt.Trace, opts Options) (Result, error) {
	s := &shrinker{m: m, schema: m.Describe(), base: t, opts: opts, max: opts.MaxReplays, cache: map[string]int{}}
	if s.max <= 0 {
		s.max = DefaultMaxReplays
	}
	res := Result{OriginalLen: len(t.Events)}
	if opts.Oracle != nil {
		n, ok, err := opts.Oracle(t.Events)
		s.replays++
		if err != nil {
			return res, err
		}
		if !ok || n <= 0 || n > len(t.Events) {
			return res, ErrNotReproducing
		}
		return s.run(t, slices.Clone(t.Events[:n]), res)
	}
	// Normalize: replay once with steps to obtain the model's own decoded
	// copies of every event (raw trace choices become typed values) and to
	// truncate at the first reproduction.
	r, err := twinrt.Replay(m, t, twinrt.ReplayOptions{Steps: true, Abort: opts.Abort})
	s.replays++
	if err != nil {
		return res, err
	}
	if !r.Valid || !hasName(r, t.Violation) {
		return res, ErrNotReproducing
	}
	cur := make([]twinrt.Event, r.Applied)
	for i := 0; i < r.Applied; i++ {
		cur[i] = r.Steps[i].Event
	}
	return s.run(t, cur, res)
}

// run is the shrink loop over the normalized events cur.
func (s *shrinker) run(t twinrt.Trace, cur []twinrt.Event, res Result) (Result, error) {
	opts := s.opts
	minimal := false
	for !s.exhausted() {
		before := key(cur)
		if !opts.Exhaustive {
			cur = s.ddmin(cur)
			cur = s.removeWindows(cur)
		}
		cur = s.simplifyFaults(cur)
		cur = s.simplifyValues(cur)
		cur = s.renameInstances(cur)
		if s.exhausted() {
			break
		}
		if key(cur) == before {
			minimal = true
			break
		}
	}
	if s.err != nil {
		return res, s.err
	}
	res.Trace = t
	res.Trace.Events = cur
	res.Minimal = minimal
	res.ShrunkLen = len(cur)
	res.Replays = s.replays
	return res, nil
}

func (s *shrinker) exhausted() bool {
	return s.err != nil || s.replays >= s.max || s.opts.Abort.IsSet()
}

// test replays candidate es. It returns the length of the reproducing
// prefix (the trace truncated at the first state where the failure is
// observed, §9 step 5), or 0 if the candidate is invalid or does not
// reproduce. Results are cached per session.
func (s *shrinker) test(es []twinrt.Event) int {
	k := key(es)
	if n, ok := s.cache[k]; ok {
		return n
	}
	if s.exhausted() {
		return 0
	}
	if s.opts.Oracle != nil {
		return s.testOracle(k, es)
	}
	t := s.base
	t.Events = es
	r, err := twinrt.Replay(s.m, t, twinrt.ReplayOptions{Abort: s.opts.Abort})
	s.replays++
	if err != nil && !errors.Is(err, twinrt.ErrAborted) {
		s.err = err // a model failure, not a failing candidate
		return 0
	}
	n := 0
	if err == nil && r.Valid && hasName(r, s.base.Violation) {
		n = r.Applied
		if n == 0 && len(es) > 0 {
			n = -1 // reproduces with the empty trace
		}
	}
	s.cache[k] = n
	return n
}

// testOracle is test with Options.Oracle as the reproduction check.
func (s *shrinker) testOracle(k string, es []twinrt.Event) int {
	n, ok, err := s.opts.Oracle(es)
	s.replays++
	if err != nil {
		if !errors.Is(err, twinrt.ErrAborted) {
			s.err = err
		}
		return 0
	}
	switch {
	case !ok || n < 0 || n > len(es):
		n = 0
	case n == 0 && len(es) > 0:
		n = -1
	}
	s.cache[k] = n
	return n
}

// accept tests a candidate and returns the truncated reproducing trace.
func (s *shrinker) accept(es []twinrt.Event) ([]twinrt.Event, bool) {
	switch n := s.test(es); {
	case n == 0:
		return nil, false
	case n < 0:
		return []twinrt.Event{}, true
	default:
		return es[:n], true
	}
}

// ddmin is delta debugging over the event list (§9 step 1).
func (s *shrinker) ddmin(es []twinrt.Event) []twinrt.Event {
	if len(es) > 0 {
		if out, ok := s.accept(nil); ok {
			return out
		}
	}
	n := 2
	for len(es) >= 2 && !s.exhausted() {
		chunks := split(es, n)
		reduced := false
		// Try each chunk alone, then each complement.
		for _, c := range chunks {
			if s.exhausted() {
				return es
			}
			if out, ok := s.accept(c); ok && len(out) < len(es) {
				es, n, reduced = out, 2, true
				break
			}
		}
		if !reduced {
			for i := range chunks {
				if s.exhausted() {
					return es
				}
				comp := complement(chunks, i)
				if out, ok := s.accept(comp); ok && len(out) < len(es) {
					es, reduced = out, true
					n = max(n-1, 2)
					break
				}
			}
		}
		if !reduced {
			if n >= len(es) {
				break
			}
			n = min(2*n, len(es))
		}
	}
	if len(es) == 1 {
		if out, ok := s.accept(nil); ok {
			return out
		}
	}
	return es
}

// maxWindow bounds the contiguous block length removeWindows tries.
const maxWindow = 8

// removeWindows tries deleting every contiguous block of 2..maxWindow
// events, shortest blocks first, restarting after each success (§9 step 1,
// continued). ddmin ends 1-minimal, but events that only make sense
// together — a request, its handling and its reply; a write pair that
// cancels out — survive it whenever its chunk boundaries split the block.
func (s *shrinker) removeWindows(es []twinrt.Event) []twinrt.Event {
	for k := 2; k <= maxWindow && k < len(es); k++ {
		for i := 0; i+k <= len(es); i++ {
			if s.exhausted() {
				return es
			}
			cand := make([]twinrt.Event, 0, len(es)-k)
			cand = append(append(cand, es[:i]...), es[i+k:]...)
			if out, ok := s.accept(cand); ok && len(out) < len(es) {
				es = out
				k, i = 1, len(es) // restart from the shortest blocks
			}
		}
	}
	return es
}

func split(es []twinrt.Event, n int) [][]twinrt.Event {
	out := make([][]twinrt.Event, 0, n)
	start := 0
	for i := 0; i < n; i++ {
		end := start + (len(es)-start)/(n-i)
		out = append(out, es[start:end])
		start = end
	}
	return out
}

func complement(chunks [][]twinrt.Event, skip int) []twinrt.Event {
	var out []twinrt.Event
	for i, c := range chunks {
		if i != skip {
			out = append(out, c...)
		}
	}
	return out
}

// simplifyFaults replaces partial faults by crashes, lowers cut points, and
// removes duplicate/reorder faults (§9 step 2).
func (s *shrinker) simplifyFaults(es []twinrt.Event) []twinrt.Event {
	for i := 0; i < len(es) && !s.exhausted(); i++ {
		e := es[i]
		switch e.Type {
		case twinrt.EventPartial:
			crash := twinrt.Event{Type: twinrt.EventCrash, Instance: e.Instance}
			if out, ok := s.accept(with(es, i, crash)); ok {
				es = out
				continue
			}
			for k := 1; k < e.Cut && !s.exhausted(); k++ {
				c := e
				c.Cut = k
				if out, ok := s.accept(with(es, i, c)); ok {
					es = out
					break
				}
			}
		case twinrt.EventDuplicate, twinrt.EventReorder:
			if out, ok := s.accept(without(es, i)); ok {
				es = out
				i--
			}
		}
	}
	return es
}

// simplifyValues tries smaller params and choose results, in canonical
// domain order (§9 step 3).
func (s *shrinker) simplifyValues(es []twinrt.Event) []twinrt.Event {
	for i := 0; i < len(es) && !s.exhausted(); i++ {
		e := es[i]
		if as := s.schema.Action(e.Action); as != nil && len(e.Params) > 0 {
			for _, p := range as.Params {
				cur, ok := es[i].Params[p.Name]
				if !ok {
					continue
				}
				pt := p.Type
				for _, c := range smaller(&pt, cur) {
					if s.exhausted() {
						break
					}
					n := es[i]
					n.Params = maps(n.Params)
					n.Params[p.Name] = c
					if out, ok := s.accept(with(es, i, n)); ok {
						es = out
						break
					}
				}
				if i >= len(es) {
					return es
				}
			}
		}
		for k := 0; i < len(es) && k < len(es[i].Choices) && !s.exhausted(); k++ {
			cur := es[i].Choices[k]
			for _, c := range smaller(cur.Type(), cur) {
				if s.exhausted() {
					break
				}
				n := es[i]
				n.Choices = slices.Clone(n.Choices)
				n.Choices[k] = c
				if out, ok := s.accept(with(es, i, n)); ok {
					es = out
					break
				}
			}
		}
	}
	return es
}

// maxScan bounds how far into a domain smaller looks for candidates.
const maxScan = 1 << 16

// smaller returns up to maxCandidatesPerValue values of t before cur in
// canonical order, smallest first: the first half of the budget from the
// start of the domain, the rest spread evenly over the remaining values
// below cur (ending just below cur), so a reproducing value far from the
// domain start can still be found.
func smaller(t *twinrt.TypeRef, cur twinrt.Value) []twinrt.Value {
	if t == nil {
		return nil
	}
	var below []twinrt.Value
	for v := range twinrt.Domain(t) {
		if twinrt.Compare(v, cur) >= 0 || len(below) == maxScan {
			break
		}
		below = append(below, v)
	}
	if len(below) <= maxCandidatesPerValue {
		return below
	}
	head := maxCandidatesPerValue / 2
	out := slices.Clone(below[:head])
	rest := below[head:]
	k := maxCandidatesPerValue - head
	for i := 1; i <= k; i++ {
		idx := i*len(rest)/k - 1
		if idx >= 0 && (len(out) == head || twinrt.Compare(rest[idx], out[len(out)-1]) > 0) {
			out = append(out, rest[idx])
		}
	}
	return out
}

// renameInstances relabels instances within each actor so the lowest
// indexes are used first, in order of first appearance (§9 step 4).
func (s *shrinker) renameInstances(es []twinrt.Event) []twinrt.Event {
	if len(es) == 0 || s.exhausted() {
		return es
	}
	order := map[string][]int{}
	note := func(actor string, idx int) {
		if actor == "" || idx < 0 || slices.Contains(order[actor], idx) {
			return
		}
		order[actor] = append(order[actor], idx)
	}
	for _, e := range es {
		note(e.Instance.Actor, e.Instance.Index)
		if e.Message != nil {
			note(e.Message.Sender.Actor, e.Message.Sender.Index)
			note(e.Message.Dest.Actor, e.Message.Dest.Index)
		}
		visit := func(actor string, idx int) int { note(actor, idx); return idx }
		for _, p := range s.paramOrder(e) {
			twinrt.RelabelRefs(e.Params[p], visit)
		}
		for _, c := range e.Choices {
			twinrt.RelabelRefs(c, visit)
		}
	}
	perm := map[string]map[int]int{}
	identity := true
	for _, a := range s.schema.Actors {
		seen := order[a.Name]
		pm := map[int]int{}
		next := 0
		for _, idx := range seen {
			pm[idx] = next
			next++
		}
		for idx := 0; idx < a.Count; idx++ {
			if _, ok := pm[idx]; !ok {
				pm[idx] = next
				next++
			}
		}
		for k, v := range pm {
			if k != v {
				identity = false
			}
		}
		perm[a.Name] = pm
	}
	if identity {
		return es
	}
	f := func(actor string, idx int) int {
		if pm, ok := perm[actor]; ok {
			if n, ok := pm[idx]; ok {
				return n
			}
		}
		return idx
	}
	ri := func(r twinrt.InstanceRef) twinrt.InstanceRef {
		if r.Actor == "" {
			return r
		}
		return twinrt.InstanceRef{Actor: r.Actor, Index: f(r.Actor, r.Index)}
	}
	out := make([]twinrt.Event, len(es))
	for i, e := range es {
		n := e
		n.Instance = ri(e.Instance)
		if e.Message != nil {
			m := *e.Message
			m.Sender, m.Dest = ri(m.Sender), ri(m.Dest)
			n.Message = &m
		}
		if len(e.Params) > 0 {
			n.Params = make(map[string]twinrt.Value, len(e.Params))
			for k, v := range e.Params {
				n.Params[k] = twinrt.RelabelRefs(v, f)
			}
		}
		if len(e.Choices) > 0 {
			n.Choices = make([]twinrt.Value, len(e.Choices))
			for k, v := range e.Choices {
				n.Choices[k] = twinrt.RelabelRefs(v, f)
			}
		}
		out[i] = n
	}
	if r, ok := s.accept(out); ok {
		return r
	}
	return es
}

// paramOrder returns e's param names in declaration order.
func (s *shrinker) paramOrder(e twinrt.Event) []string {
	as := s.schema.Action(e.Action)
	if as == nil {
		return nil
	}
	out := make([]string, 0, len(as.Params))
	for _, p := range as.Params {
		if _, ok := e.Params[p.Name]; ok {
			out = append(out, p.Name)
		}
	}
	return out
}

func with(es []twinrt.Event, i int, e twinrt.Event) []twinrt.Event {
	out := slices.Clone(es)
	out[i] = e
	return out
}

func without(es []twinrt.Event, i int) []twinrt.Event {
	out := make([]twinrt.Event, 0, len(es)-1)
	out = append(out, es[:i]...)
	return append(out, es[i+1:]...)
}

func maps(m map[string]twinrt.Value) map[string]twinrt.Value {
	out := make(map[string]twinrt.Value, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func hasName(r twinrt.ReplayResult, name string) bool {
	return slices.Contains(r.Names(), name)
}

// key identifies an event list for the replay cache.
func key(es []twinrt.Event) string {
	b := make([]byte, 0, 64*len(es))
	for _, e := range es {
		j, err := e.MarshalJSON()
		if err != nil {
			j = []byte(e.String())
		}
		b = append(b, j...)
		b = append(b, '\n')
	}
	return string(b)
}
