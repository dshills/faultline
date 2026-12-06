package exitcode

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

func TestFromError(t *testing.T) {
	sentinel := errors.New("sentinel")
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, OK},
		{"uncategorized", errors.New("x"), Internal},
		{"single", Wrap(Model, errors.New("bad")), Model},
		{"join lowest", errors.Join(Wrap(Model, errors.New("a")), Wrap(Violation, errors.New("b"))), Violation},
		{"violation and io", errors.Join(Wrap(Violation, errors.New("a")), Wrap(IO, errors.New("b"))), Violation},
		{"nested join", errors.Join(Wrap(IO, errors.New("a")), errors.Join(Wrap(FreezeState, errors.New("b")), Wrap(Model, errors.New("c")))), Model},
		{"context wrapped", fmt.Errorf("compile twin: %w", Wrap(Model, sentinel)), Model},
		{"join with uncategorized", errors.Join(Wrap(IO, errors.New("a")), errors.New("plain")), Internal},
		{"categorized wrapping lower", Wrap(IO, Wrap(Violation, errors.New("v"))), Violation},
		{"categorized wrapping higher", Wrap(Violation, Wrap(IO, errors.New("v"))), Violation},
		{"wrapped join", fmt.Errorf("ctx: %w", errors.Join(Wrap(Extraction, errors.New("a")), Wrap(Model, errors.New("b")))), Extraction},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := FromError(c.err); got != c.want {
				t.Fatalf("FromError = %d, want %d", got, c.want)
			}
		})
	}
}

func TestErrorsIsAsThroughWrappers(t *testing.T) {
	base := fmt.Errorf("write lock: %w", fs.ErrPermission)
	err := fmt.Errorf("freeze: %w", errors.Join(Wrap(IO, base), Wrap(Violation, errors.New("v"))))
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatal("errors.Is lost fs.ErrPermission")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatal("errors.As lost *Error")
	}
	msg := err.Error()
	for _, want := range []string{"write lock", "v"} {
		if !contains(msg, want) {
			t.Fatalf("message %q missing %q", msg, want)
		}
	}
}

func TestWrapNil(t *testing.T) {
	if Wrap(Model, nil) != nil {
		t.Fatal("Wrap(nil) should be nil")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
