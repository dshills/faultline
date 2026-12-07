package redact

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestSecrets(t *testing.T) {
	got := Secrets(envMap(map[string]string{
		"ANTHROPIC_API_KEY":  "sk-ant-abcdefgh",
		"OPENAI_API_KEY":     "short",
		"GEMINI_API_KEY":     "",
		"OPENROUTER_API_KEY": "sk-ant-abcdefgh", // duplicate
		"UNRELATED":          "unrelated-value-long",
	}))
	if len(got) != 1 || got[0] != "sk-ant-abcdefgh" {
		t.Fatalf("Secrets() = %v", got)
	}
}

func TestSecretsLongestFirst(t *testing.T) {
	got := Secrets(envMap(map[string]string{
		"ANTHROPIC_API_KEY": "abcdefgh",
		"OPENAI_API_KEY":    "abcdefgh-longer",
	}))
	if len(got) != 2 || got[0] != "abcdefgh-longer" {
		t.Fatalf("Secrets() = %v", got)
	}
}

func TestString(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		secrets []string
		want    string
	}{
		{"none", "hello", nil, "hello"},
		{"single", "key=sk-12345678 end", []string{"sk-12345678"}, "key=[REDACTED] end"},
		{"multiple occurrences", "aaaaaaaa/aaaaaaaa", []string{"aaaaaaaa"}, "[REDACTED]/[REDACTED]"},
		{"short ignored", "abc", []string{"abc"}, "abc"},
		{"overlap longest wins", "abcdefgh-longer", []string{"abcdefgh", "abcdefgh-longer"}, "[REDACTED]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := String(tt.in, tt.secrets); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

type stringer string

func (s stringer) String() string { return string(s) }

func TestHandler(t *testing.T) {
	const secret = "sk-supersecret-123"
	var buf bytes.Buffer
	h := NewHandler(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}), []string{secret})
	log := slog.New(h).With("pre", "x"+secret).WithGroup("g")
	log.Info("calling with "+secret,
		"s", secret,
		"err", errors.New("bad key "+secret),
		"str", stringer(secret),
		"bytes", []byte(secret),
		"n", 42,
		slog.Group("inner", "k", secret),
	)
	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("secret leaked: %s", out)
	}
	if strings.Count(out, Placeholder) != 7 {
		t.Errorf("expected 7 placeholders, got output %s", out)
	}
	if !strings.Contains(out, "g.n=42") {
		t.Errorf("non-string attr altered: %s", out)
	}
	if !h.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("Enabled should delegate")
	}
}

type payload struct {
	Name string
	Key  string
	Nest *payload
}

func TestHandlerStructuredValues(t *testing.T) {
	const secret = "sk-structured-secret-42"
	for _, mk := range []struct {
		name string
		h    func(*bytes.Buffer) slog.Handler
	}{
		{"text", func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) }},
		{"json", func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) }},
	} {
		t.Run(mk.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := slog.New(NewHandler(mk.h(&buf), []string{secret}))
			log.Info("m",
				"map", map[string]string{"k": secret},
				"struct", payload{Name: "a", Key: secret},
				"nested", &payload{Name: "outer", Nest: &payload{Key: secret}},
				"slice", []string{"x", secret},
				"clean", map[string]int{"n": 1},
				secret, "secret used as key",
			)
			log.WithGroup(secret).Info("grouped", "k", "v")
			out := buf.String()
			if strings.Contains(out, secret) {
				t.Fatalf("secret leaked: %s", out)
			}
			if !strings.Contains(out, "n") || strings.Count(out, Placeholder) < 6 {
				t.Errorf("unexpected output: %s", out)
			}
		})
	}
}

func TestHandlerRendersStructuredValuesOnce(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), []string{"sk-not-present-123"}))
	log.Info("m", "clean", map[string]int{"n": 1})
	if !strings.Contains(buf.String(), `"clean":"{\"n\":1}"`) {
		t.Fatalf("unexpected rendering: %s", buf.String())
	}
}

const b64Secret = "sk-bytes-secret-0123456789!?"

func TestHandlerByteSlicesInMap(t *testing.T) {
	for _, newH := range []func(*bytes.Buffer) slog.Handler{
		func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
	} {
		var buf bytes.Buffer
		log := slog.New(NewHandler(newH(&buf), []string{b64Secret}))
		log.Info("m", "payload", map[string][]byte{"key": []byte(b64Secret)}, "raw", []byte(b64Secret))
		out := buf.String()
		for _, enc := range []string{
			b64Secret,
			base64.StdEncoding.EncodeToString([]byte(b64Secret)),
			base64.RawURLEncoding.EncodeToString([]byte(b64Secret)),
		} {
			if strings.Contains(out, enc) {
				t.Fatalf("secret (or encoding %q) leaked: %s", enc, out)
			}
		}
		if strings.Count(out, Placeholder) != 2 {
			t.Errorf("want 2 placeholders: %s", out)
		}
	}
}

func TestBase64EncodingsCovered(t *testing.T) {
	// The secret contains bytes that differ between the std and URL alphabets.
	got := withEncodings([]string{b64Secret, "short"})
	for _, enc := range []string{
		base64.StdEncoding.EncodeToString([]byte(b64Secret)),
		base64.RawStdEncoding.EncodeToString([]byte(b64Secret)),
		base64.URLEncoding.EncodeToString([]byte(b64Secret)),
		base64.RawURLEncoding.EncodeToString([]byte(b64Secret)),
	} {
		if String("x"+enc+"y", got) != "x"+Placeholder+"y" {
			t.Errorf("encoding %q not redacted", enc)
		}
	}
	for _, s := range got {
		if s == "short" {
			t.Error("short secret kept")
		}
	}
}

type failingMarshaler struct{ secret string }

func (f failingMarshaler) MarshalJSON() ([]byte, error) {
	return nil, errors.New("cannot marshal " + f.secret)
}

func TestHandlerMarshalErrorRedacted(t *testing.T) {
	const secret = "sk-marshal-err-secret-1"
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), []string{secret}))
	log.Info("m", "v", failingMarshaler{secret: secret})
	out := buf.String()
	if strings.Contains(out, secret) || !strings.Contains(out, "cannot marshal "+Placeholder) {
		t.Fatalf("output: %s", out)
	}
}

// statefulMarshaler is clean on its first serialization and leaks the
// secret on every later one.
type statefulMarshaler struct {
	calls  *int
	secret string
}

func (s statefulMarshaler) MarshalJSON() ([]byte, error) {
	*s.calls++
	if *s.calls == 1 {
		return []byte(`"clean"`), nil
	}
	return json.Marshal(s.secret)
}

func TestHandlerStatefulMarshalerSerializedOnce(t *testing.T) {
	const secret = "sk-stateful-secret-12"
	for _, newH := range []func(*bytes.Buffer) slog.Handler{
		func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
	} {
		var buf bytes.Buffer
		calls := 0
		log := slog.New(NewHandler(newH(&buf), []string{secret}))
		log.Info("m", "v", statefulMarshaler{calls: &calls, secret: secret})
		if strings.Contains(buf.String(), secret) || calls != 1 {
			t.Fatalf("calls = %d, output: %s", calls, buf.String())
		}
	}
}

func TestHandlerCyclicValue(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewTextHandler(&buf, nil), []string{"sk-cycle-secret-1234"}))
	log.Info("m", "cyclic", m) // must not overflow the stack
	if !strings.Contains(buf.String(), "!ERROR") {
		t.Fatalf("output: %s", buf.String())
	}
}

func TestEmbeddedSecretInBytes(t *testing.T) {
	const secret = "sk-embedded-secret-123"
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), []string{secret}))
	log.Info("x", "payload", map[string][]byte{"k": []byte("prefix:" + secret + ":suffix")})
	out := buf.String()
	if strings.Contains(out, base64.StdEncoding.EncodeToString([]byte("prefix:"+secret+":suffix"))) || strings.Contains(out, secret) {
		t.Fatalf("leak: %s", out)
	}
	if !strings.Contains(out, Placeholder) {
		t.Fatalf("no placeholder: %s", out)
	}
}

func TestEscapedSecretInStructured(t *testing.T) {
	const secret = "sk-a&b<c>d-12345"
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), []string{secret}))
	log.Info("x", "payload", map[string]string{secret: "v:" + secret})
	out := buf.String()
	if strings.Contains(out, "a\\\\u0026b") || strings.Contains(out, "u0026b") || strings.Contains(out, secret) {
		t.Fatalf("leak: %s", out)
	}
}

func TestScalarAndEncodedStringAttrs(t *testing.T) {
	const secret = "12345678"
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), []string{secret}))
	enc := base64.URLEncoding.EncodeToString([]byte("prefix:" + secret))
	log.Info(enc, "n", 12345678, "s", enc, "ok", 7)
	out := buf.String()
	if strings.Contains(out, secret) || strings.Contains(out, enc) || !strings.Contains(out, `"ok":7`) {
		t.Fatalf("leak or lost native type: %s", out)
	}
}

func TestScrubEverywhere(t *testing.T) {
	const secret = "sk-a&b<c>d-12345"
	enc := base64.StdEncoding.EncodeToString([]byte("prefix:" + secret))
	js, _ := json.Marshal(map[string]string{"k": secret})
	var buf bytes.Buffer
	log := slog.New(NewHandler(slog.NewTextHandler(&buf, nil), []string{secret}))
	log.WithGroup(enc).Info(string(js), enc, 1, "err", errors.New(enc))
	out := buf.String()
	if strings.Contains(out, enc) || strings.Contains(out, `&b<c`) || strings.Contains(out, secret) {
		t.Fatalf("leak: %s", out)
	}
}
