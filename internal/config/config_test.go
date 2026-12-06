package config

import (
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/exitcode"
)

func ptr[T any](v T) *T { return &v }

func TestParseDefaultsAndOverlay(t *testing.T) {
	c, err := Parse([]byte("llm:\n  provider: openai\n  model: m1\nexplore:\n  runs: 10\n  timeout: 5s\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Provider != "openai" || c.LLM.Model != "m1" || c.Explore.Runs != 10 {
		t.Fatalf("overlay wrong: %+v", c)
	}
	if c.Explore.Timeout.Std() != 5*time.Second || c.Explore.Depth != 50 || c.LLM.MaxRepairAttempts != 2 {
		t.Fatalf("defaults lost: %+v", c)
	}
}

func TestParseUnknownKey(t *testing.T) {
	_, err := Parse([]byte("llm:\n  provder: openai\n"))
	if err == nil || exitcode.FromError(err) != exitcode.Usage || !strings.Contains(err.Error(), "provder") {
		t.Fatalf("want usage error naming key, got %v", err)
	}
}

func TestParseRejects(t *testing.T) {
	for _, in := range []string{
		"explore:\n  timeout: -5s\n",
		"explore:\n  fault_rate: .nan\n",
		"spec: a\n---\nspec: b\n",
	} {
		if _, err := Parse([]byte(in)); exitcode.FromError(err) != exitcode.Usage {
			t.Fatalf("%q: want usage error, got %v", in, err)
		}
	}
}

func TestResolveFlagSeedSkipsBadEnv(t *testing.T) {
	s, err := Resolve(Defaults(), Env{"FAULTLINE_SEED": "junk"}, Overrides{Seed: ptr(uint64(3))})
	if err != nil || s.Seed != 3 {
		t.Fatalf("%v %d", err, s.Seed)
	}
}

func TestResolveProviderOverrideFixesFile(t *testing.T) {
	c := Defaults()
	c.LLM.Provider = "bogus"
	s, err := Resolve(c, Env{"FAULTLINE_LLM_PROVIDER": "openai"}, Overrides{})
	if err != nil || s.LLM.Provider != "openai" {
		t.Fatalf("%v %s", err, s.LLM.Provider)
	}
}

func TestParseEmpty(t *testing.T) {
	c, err := Parse(nil)
	if err != nil || c.Explore.Runs != 100000 {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestResolvePrecedence(t *testing.T) {
	base := Defaults()
	file := Defaults()
	file.LLM.Provider = "gemini"
	file.LLM.Model = "file-model"
	cases := []struct {
		name         string
		cfg          Config
		env          Env
		o            Overrides
		wantProvider string
		wantModel    string
		wantSeed     uint64
		wantSeedSet  bool
	}{
		{"defaults", base, nil, Overrides{}, "anthropic", "", 0, false},
		{"file", file, nil, Overrides{}, "gemini", "file-model", 0, false},
		{"env over file", file, Env{"FAULTLINE_LLM_PROVIDER": "openai", "FAULTLINE_LLM_MODEL": "env-model", "FAULTLINE_SEED": "7"}, Overrides{}, "openai", "env-model", 7, true},
		{"flag over env", file, Env{"FAULTLINE_LLM_PROVIDER": "openai", "FAULTLINE_LLM_MODEL": "env-model", "FAULTLINE_SEED": "7"}, Overrides{Provider: ptr("openrouter"), Model: ptr("flag-model"), Seed: ptr(uint64(9))}, "openrouter", "flag-model", 9, true},
		{"flag over file", file, nil, Overrides{Model: ptr("flag-model")}, "gemini", "flag-model", 0, false},
		{"env seed only", base, Env{"FAULTLINE_SEED": "42"}, Overrides{}, "anthropic", "", 42, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := Resolve(c.cfg, c.env, c.o)
			if err != nil {
				t.Fatal(err)
			}
			if s.LLM.Provider != c.wantProvider || s.LLM.Model != c.wantModel || s.Seed != c.wantSeed || s.SeedSet != c.wantSeedSet {
				t.Fatalf("got provider=%s model=%s seed=%d set=%v", s.LLM.Provider, s.LLM.Model, s.Seed, s.SeedSet)
			}
		})
	}
}

func TestResolveBadSeedAndProvider(t *testing.T) {
	if _, err := Resolve(Defaults(), Env{"FAULTLINE_SEED": "x"}, Overrides{}); exitcode.FromError(err) != exitcode.Usage {
		t.Fatalf("bad seed: %v", err)
	}
	if _, err := Resolve(Defaults(), Env{"FAULTLINE_LLM_PROVIDER": "nope"}, Overrides{}); exitcode.FromError(err) != exitcode.Usage {
		t.Fatalf("bad provider: %v", err)
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	b, err := Marshal(Defaults())
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if c.Explore.Timeout != Defaults().Explore.Timeout || *c.Plan != "specs/PLAN.md" {
		t.Fatalf("round trip: %+v", c)
	}
}
