package explore

import "sync"

// ordered dispatches work indexes 0..limit-1 to workers within a bounded
// window ahead of a single consumer, and hands results to the consumer
// strictly in index order (§8.5). It is the only structure shared between
// workers and the consumer.
//
// Workers call take to get the next index; take blocks while the index would
// be window or more ahead of the consumer (backpressure), so at most window
// results are ever buffered. The consumer calls next to receive results in
// index order, and stop to end dispatch at a cutoff it decides; workers never
// decide the cutoff.
//
// ordered also implements the exhaustive mode's encoding quota: reserve
// admits bytes for an index, always admitting the next index to be consumed.
type ordered[T any] struct {
	mu        sync.Mutex
	cond      *sync.Cond
	dispatch  int // next index to hand to a worker
	limit     int // indexes >= limit are never dispatched
	committed int // number of results the consumer has taken
	window    int
	buf       []*T // ring indexed by i % window
	present   []bool
	buffered  int
	stopped   bool

	// Quota (exhaustive mode).
	quota    int64
	used     int64   // reserved bytes of indexes other than committed
	reserved []int64 // ring: bytes reserved by index while not exempt

	// Test instrumentation.
	maxBuffered int
	maxUsed     int64
	onFull      func()
	onQuotaWait func()
}

func newOrdered[T any](limit, window int) *ordered[T] {
	o := &ordered[T]{
		limit:    limit,
		window:   window,
		buf:      make([]*T, window),
		present:  make([]bool, window),
		reserved: make([]int64, window),
	}
	o.cond = sync.NewCond(&o.mu)
	return o
}

// take returns the next index to work on, or false when dispatch is over.
func (o *ordered[T]) take() (int, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		if o.stopped || o.dispatch >= o.limit {
			return 0, false
		}
		if o.dispatch < o.committed+o.window {
			i := o.dispatch
			o.dispatch++
			return i, true
		}
		if o.onFull != nil {
			o.onFull()
		}
		o.cond.Wait()
	}
}

// put stores the result for index i. Results for indexes beyond a cutoff are
// discarded.
func (o *ordered[T]) put(i int, r *T) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if i >= o.limit || i < o.committed {
		return
	}
	slot := i % o.window
	o.buf[slot] = r
	o.present[slot] = true
	o.buffered++
	if o.buffered > o.maxBuffered {
		o.maxBuffered = o.buffered
	}
	o.cond.Broadcast()
}

// next blocks until the result for the next index is available and returns
// it with its index; ok is false when every index below limit was consumed
// or dispatch was stopped.
func (o *ordered[T]) next() (r *T, i int, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		if o.committed >= o.limit || o.stopped {
			return nil, 0, false
		}
		slot := o.committed % o.window
		if o.present[slot] {
			r = o.buf[slot]
			o.buf[slot], o.present[slot] = nil, false
			o.buffered--
			i = o.committed
			o.committed++
			// The new next-to-commit index becomes exempt from the quota.
			ns := o.committed % o.window
			o.used -= o.reserved[ns]
			o.reserved[ns] = 0
			o.cond.Broadcast()
			return r, i, true
		}
		o.cond.Wait()
	}
}

// stop ends dispatch: no index >= limit is dispatched and the consumer's
// next returns false. Blocked workers wake up.
func (o *ordered[T]) stop(limit int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stopped = true
	if limit < o.limit {
		o.limit = limit
	}
	o.cond.Broadcast()
}

// wake wakes every blocked goroutine so it can re-check cancellation.
func (o *ordered[T]) wake() {
	o.mu.Lock()
	o.cond.Broadcast()
	o.mu.Unlock()
}

// reserve admits n bytes of buffered output for index i under the quota.
// The next index to be consumed is always admitted, so the consumer can
// always make progress. Otherwise reserve waits until the bytes fit, the
// index becomes next, dispatch stops, or cancelled reports true; it returns
// false in the last two cases.
func (o *ordered[T]) reserve(i int, n int64, cancelled func() bool) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		if o.stopped || cancelled() {
			return false
		}
		if i == o.committed {
			return true
		}
		if o.used+n <= o.quota {
			o.used += n
			o.reserved[i%o.window] += n
			if o.used > o.maxUsed {
				o.maxUsed = o.used
			}
			return true
		}
		if o.onQuotaWait != nil {
			o.onQuotaWait()
		}
		o.cond.Wait()
	}
}

// peakUsed returns the most bytes ever reserved by non-exempt indexes.
func (o *ordered[T]) peakUsed() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.maxUsed
}
