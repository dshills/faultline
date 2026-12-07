//go:build buggy

package orders

// seededBug makes Cancel forget the refund (build with -tags buggy).
const seededBug = true
