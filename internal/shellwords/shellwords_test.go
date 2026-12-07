package shellwords

import (
	"errors"
	"reflect"
	"testing"
)

func TestSplit(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   \t\n ", nil},
		{"go run ./cmd/adapter", []string{"go", "run", "./cmd/adapter"}},
		{"  a   b\tc\nd  ", []string{"a", "b", "c", "d"}},
		{`'single quoted' x`, []string{"single quoted", "x"}},
		{`'no \escapes $HOME "here"'`, []string{`no \escapes $HOME "here"`}},
		{`"double quoted" x`, []string{"double quoted", "x"}},
		{`"a \"b\" \\ \$ \` + "`" + `"`, []string{"a \"b\" \\ $ `"}},
		{`"keep \n and \x"`, []string{`keep \n and \x`}},
		{`a\ b c`, []string{"a b", "c"}},
		{`\'\"\\`, []string{`'"\`}},
		{`"" '' x`, []string{"", "", "x"}},
		{`pre"mid"'post' next`, []string{"premidpost", "next"}},
		{"a\\\nb", []string{"ab"}},
		{"\"a\\\nb\"", []string{"ab"}},
		{`--flag="x y" -k='v w'`, []string{"--flag=x y", "-k=v w"}},
		{"héllo 'wörld'", []string{"héllo", "wörld"}},
		{"$HOME `cmd` a|b > c", []string{"$HOME", "`cmd`", "a|b", ">", "c"}},
	}
	for _, tt := range tests {
		got, err := Split(tt.in)
		if err != nil {
			t.Errorf("Split(%q): %v", tt.in, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Split(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSplitErrors(t *testing.T) {
	tests := []struct {
		in   string
		want error
	}{
		{`'open`, ErrUnterminatedSingle},
		{`a 'b c`, ErrUnterminatedSingle},
		{`"open`, ErrUnterminatedDouble},
		{`"esc \"`, ErrUnterminatedDouble},
		{`x \`, ErrTrailingBackslash},
	}
	for _, tt := range tests {
		got, err := Split(tt.in)
		if !errors.Is(err, tt.want) || got != nil {
			t.Errorf("Split(%q) = %q, %v; want error %v", tt.in, got, err, tt.want)
		}
	}
}

func FuzzSplit(f *testing.F) {
	for _, s := range []string{"a b", `'x' "y"`, `\ `, `"\"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		words, err := Split(s)
		if err != nil {
			return
		}
		// Re-quoting every word with single quotes round-trips.
		var line string
		for i, w := range words {
			if i > 0 {
				line += " "
			}
			q := "'"
			for _, r := range w {
				if r == '\'' {
					q += `'\''`
				} else {
					q += string(r)
				}
			}
			line += q + "'"
		}
		again, err := Split(line)
		if err != nil || !reflect.DeepEqual(again, words) {
			t.Fatalf("round trip of %q: %q -> %q (%v)", s, words, again, err)
		}
	})
}
