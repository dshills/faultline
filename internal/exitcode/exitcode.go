// Package exitcode maps categorized errors to Faultline's stable process exit
// codes (SPEC.md §5.4).
package exitcode

import (
	"fmt"
)

// Exit codes. They are stable across versions.
const (
	OK          = 0 // success
	Violation   = 1 // invariant violation, deadlock, or conformance failure
	Usage       = 2 // bad flags, missing files, invalid config
	Extraction  = 3 // LLM extraction failure
	Model       = 4 // IR validation, codegen, or Go build failure
	FreezeState = 5 // missing/stale lock or refused freeze
	Internal    = 6 // bug in Faultline
	External    = 7 // external tool failure (conform --go-test)
	IO          = 8 // a file Faultline must persist could not be written
)

// Error attaches an exit code to an error.
type Error struct {
	Code int
	Err  error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit code %d", e.Code)
	}
	return e.Err.Error()
}

// Unwrap returns the wrapped error so errors.Is/As keep working.
func (e *Error) Unwrap() error { return e.Err }

// Wrap categorizes err with code. A nil err yields nil.
func Wrap(code int, err error) error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Err: err}
}

// Errorf formats a new categorized error. %w verbs are honored.
func Errorf(code int, format string, args ...any) error {
	return &Error{Code: code, Err: fmt.Errorf(format, args...)}
}

// FromError returns the process exit code for err. It walks the full error
// tree, including nested errors.Join values, and returns the lowest non-zero
// code found. Errors that carry no category map to Internal.
func FromError(err error) int {
	if err == nil {
		return OK
	}
	if code, ok := codeOf(err); ok {
		return code
	}
	return Internal
}

// codeOf returns the lowest categorized code in err's tree. It walks the
// tree by hand (rather than errors.As, which stops at the first match) so a
// join resolves to its lowest member code.
func codeOf(err error) (int, bool) {
	if ce, ok := err.(*Error); ok { //nolint:errorlint // manual tree walk
		if ce.Err != nil {
			if inner, ok := codeOf(ce.Err); ok && inner != OK && (ce.Code == OK || inner < ce.Code) {
				return inner, true
			}
		}
		return ce.Code, true
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok { //nolint:errorlint // manual tree walk
		best, found := 0, false
		for _, e := range j.Unwrap() {
			if e == nil {
				continue
			}
			c, ok := codeOf(e)
			if !ok {
				c = Internal
			}
			if c == OK {
				continue
			}
			if !found || c < best {
				best, found = c, true
			}
		}
		return best, found
	}
	if u, ok := err.(interface{ Unwrap() error }); ok { //nolint:errorlint // manual tree walk
		if inner := u.Unwrap(); inner != nil {
			return codeOf(inner)
		}
	}
	return 0, false
}
