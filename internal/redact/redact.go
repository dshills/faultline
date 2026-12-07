// Package redact scrubs LLM provider API keys from strings and log records
// (SPEC.md §17, PLAN.md D11). API keys are read only from the providers'
// standard environment variables, so those values are the secrets to remove.
package redact

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
)

// Placeholder replaces every secret occurrence.
const Placeholder = "[REDACTED]"

// MinSecretLen is the shortest value treated as a secret. Shorter values are
// ignored so that trivially short strings do not mangle unrelated output.
const MinSecretLen = 8

// KeyEnvVars lists the environment variables holding provider API keys.
var KeyEnvVars = []string{
	"ANTHROPIC_API_KEY",
	"OPENAI_API_KEY",
	"GEMINI_API_KEY",
	"OPENROUTER_API_KEY",
}

// Secrets returns the non-empty values (length >= MinSecretLen) of the
// provider API key environment variables, longest first and de-duplicated.
// A nil env defaults to os.LookupEnv.
func Secrets(env func(string) (string, bool)) []string {
	if env == nil {
		env = os.LookupEnv
	}
	seen := make(map[string]bool, len(KeyEnvVars))
	var out []string
	for _, name := range KeyEnvVars {
		v, ok := env(name)
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) < MinSecretLen || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sortLongestFirst(out)
	return out
}

// String replaces every occurrence of each secret in s with Placeholder.
// Secrets shorter than MinSecretLen are ignored.
func String(s string, secrets []string) string {
	if s == "" || len(secrets) == 0 {
		return s
	}
	ordered := secrets
	if !sort.SliceIsSorted(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) }) {
		ordered = append([]string(nil), secrets...)
		sortLongestFirst(ordered)
	}
	for _, sec := range ordered {
		if len(sec) < MinSecretLen {
			continue
		}
		s = strings.ReplaceAll(s, sec, Placeholder)
	}
	return s
}

func sortLongestFirst(s []string) {
	sort.SliceStable(s, func(i, j int) bool { return len(s[i]) > len(s[j]) })
}

// Handler is an slog.Handler that redacts secrets from the record message,
// attribute keys, group names, and attribute values (strings, errors,
// fmt.Stringers, and arbitrary values such as maps, structs, slices, and
// byte slices, including those nested in groups) before passing the record to
// the wrapped handler. Every KindAny value reaches the wrapped handler as a
// redacted string: errors and Stringers as their text, anything else as its
// JSON rendering.
type Handler struct {
	next    slog.Handler
	secrets []string
}

// NewHandler wraps next so that every record it receives is redacted.
// Besides each secret itself, the Handler removes its standard and URL-safe
// base64 encodings (padded and unpadded), which is how encoding/json renders
// a []byte holding the secret.
func NewHandler(next slog.Handler, secrets []string) *Handler {
	return &Handler{next: next, secrets: withEncodings(secrets)}
}

// withEncodings returns secrets plus their base64 encodings, de-duplicated
// and longest first. Secrets shorter than MinSecretLen are dropped.
func withEncodings(secrets []string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		if len(s) >= MinSecretLen && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, sec := range secrets {
		if len(sec) < MinSecretLen {
			continue
		}
		b := []byte(sec)
		add(sec)
		add(base64.StdEncoding.EncodeToString(b))
		add(base64.RawStdEncoding.EncodeToString(b))
		add(base64.URLEncoding.EncodeToString(b))
		add(base64.RawURLEncoding.EncodeToString(b))
		// JSON-escaped forms (with and without HTML escaping), so a secret
		// inside pre-serialized JSON text is still found.
		if j, err := json.Marshal(sec); err == nil {
			add(string(j[1 : len(j)-1]))
		}
		var jb bytes.Buffer
		je := json.NewEncoder(&jb)
		je.SetEscapeHTML(false)
		if je.Encode(sec) == nil {
			js := strings.TrimSpace(jb.String())
			add(js[1 : len(js)-1])
		}
	}
	sortLongestFirst(out)
	return out
}

// Enabled reports whether the wrapped handler handles records at level.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle redacts r and forwards it to the wrapped handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	msg := h.scrub(r.Message)
	out := slog.NewRecord(r.Time, r.Level, msg, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.attr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

// WithAttrs returns a Handler whose pre-set attributes are redacted.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	red := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		red[i] = h.attr(a)
	}
	return &Handler{next: h.next.WithAttrs(red), secrets: h.secrets}
}

// WithGroup returns a Handler that opens group name on the wrapped handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{next: h.next.WithGroup(h.scrub(name)), secrets: h.secrets}
}

func (h *Handler) attr(a slog.Attr) slog.Attr {
	a.Key = h.scrub(a.Key)
	a.Value = h.value(a.Value)
	return a
}

func (h *Handler) value(v slog.Value) slog.Value {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.StringValue(h.scrub(v.String()))
	case slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindDuration, slog.KindTime, slog.KindBool:
		// Keep the native type unless its rendering contains a secret.
		if r := v.String(); String(r, h.secrets) != r {
			return slog.StringValue(String(r, h.secrets))
		}
		return v
	case slog.KindGroup:
		g := v.Group()
		red := make([]slog.Attr, len(g))
		for i, a := range g {
			red[i] = h.attr(a)
		}
		return slog.GroupValue(red...)
	case slog.KindAny:
		switch x := v.Any().(type) {
		case error:
			return slog.StringValue(h.scrub(x.Error()))
		case fmt.Stringer:
			return slog.StringValue(h.scrub(x.String()))
		default:
			return slog.StringValue(h.render(x))
		}
	}
	return v
}

// render turns an arbitrary value (map, struct, slice, []byte, ...) into a
// redacted string. The value is serialized exactly once, with json.Marshal
// (which detects cycles instead of overflowing the stack), and the wrapped
// handler only ever sees the redacted result, never the original value, so
// stateful or nondeterministic marshalers cannot leak a secret on a second
// serialization. A marshaling failure is replaced by its redacted error text.
func (h *Handler) render(x any) string {
	b, err := json.Marshal(x)
	if err != nil {
		return String("!ERROR: "+err.Error(), h.secrets)
	}
	return String(string(h.scrubEncodedBytes(b)), h.secrets)
}

// scrubEncodedBytes redacts the decoded content of every JSON string and
// object key in b (so JSON escaping such as \u0026 cannot hide a secret)
// and replaces any string that is the base64 encoding of bytes containing a
// secret (json.Marshal encodes []byte that way, so a secret embedded after
// a prefix is not visible as the secret's own encoding). The result is
// re-encoded without HTML escaping. b must be valid JSON.
func (h *Handler) scrubEncodedBytes(b []byte) []byte {
	if len(h.secrets) == 0 {
		return b
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return []byte(Placeholder)
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			return h.scrub(t)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
			return t
		case map[string]any:
			out := make(map[string]any, len(t))
			for k, e := range t {
				out[h.scrub(k)] = walk(e)
			}
			return out
		}
		return x
	}
	v = walk(v)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return []byte(Placeholder)
	}
	return bytes.TrimRight(out.Bytes(), "\n")
}

// encodesSecret reports whether s, taken whole, is a standard or URL-safe
// (padded or unpadded) base64 encoding of bytes containing a secret.
func (h *Handler) encodesSecret(s string) bool {
	if len(h.secrets) == 0 || len(s) < MinSecretLen {
		return false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		raw, err := enc.DecodeString(s)
		if err != nil {
			continue
		}
		for _, sec := range h.secrets {
			if bytes.Contains(raw, []byte(sec)) {
				return true
			}
		}
	}
	return false
}

// scrub is the single text-redaction path for messages, keys, group names,
// string values, and error/Stringer text: a string that is wholly a base64
// encoding of bytes containing a secret becomes Placeholder; otherwise
// every literal, base64, and JSON-escaped occurrence is replaced.
func (h *Handler) scrub(s string) string {
	if h.encodesSecret(s) {
		return Placeholder
	}
	return String(s, h.secrets)
}
