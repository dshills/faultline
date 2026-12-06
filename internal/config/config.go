// Package config loads .faultline/config.yaml and resolves settings with the
// precedence flags > environment > config file > defaults (SPEC.md §13).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/dshills/faultline/internal/exitcode"
)

// Duration is a time.Duration that (un)marshals as a Go duration string.
type Duration time.Duration

// UnmarshalYAML parses strings such as "180s" or "5m".
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	if v <= 0 {
		return fmt.Errorf("invalid duration %q: must be positive", s)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML renders the duration as a string.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// Std returns the value as a time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// LLM holds extraction provider settings.
type LLM struct {
	Provider          string   `yaml:"provider"`
	Model             string   `yaml:"model"`
	MaxRepairAttempts int      `yaml:"max_repair_attempts"`
	Timeout           Duration `yaml:"timeout"`
}

// Codegen holds code generation settings.
type Codegen struct {
	PackageDir string `yaml:"package_dir"`
}

// Explore holds exploration defaults.
type Explore struct {
	Runs      int      `yaml:"runs"`
	Depth     int      `yaml:"depth"`
	Mode      string   `yaml:"mode"`
	FaultRate float64  `yaml:"fault_rate"`
	Timeout   Duration `yaml:"timeout"`
}

// Freeze holds freeze settings.
type Freeze struct {
	MinRuns int `yaml:"min_runs"`
}

// Conform holds conformance defaults.
type Conform struct {
	Runs        int      `yaml:"runs"`
	Depth       int      `yaml:"depth"`
	StepTimeout Duration `yaml:"step_timeout"`
}

// Config mirrors .faultline/config.yaml.
type Config struct {
	Spec    string  `yaml:"spec"`
	Plan    *string `yaml:"plan,omitempty"`
	LLM     LLM     `yaml:"llm"`
	Codegen Codegen `yaml:"codegen"`
	Explore Explore `yaml:"explore"`
	Freeze  Freeze  `yaml:"freeze"`
	Conform Conform `yaml:"conform"`
}

// Providers lists the supported LLM providers.
var Providers = []string{"anthropic", "openai", "gemini", "openrouter"}

// Defaults returns the built-in defaults of §13.
func Defaults() Config {
	plan := "specs/PLAN.md"
	return Config{
		Spec: "specs/SPEC.md",
		Plan: &plan,
		LLM: LLM{
			Provider:          "anthropic",
			MaxRepairAttempts: 2,
			Timeout:           Duration(180 * time.Second),
		},
		Codegen: Codegen{PackageDir: "internal/faultlinetwin"},
		Explore: Explore{Runs: 100000, Depth: 50, Mode: "swarm", FaultRate: 0.05, Timeout: Duration(60 * time.Second)},
		Freeze:  Freeze{MinRuns: 100000},
		Conform: Conform{Runs: 2000, Depth: 30, StepTimeout: Duration(5 * time.Second)},
	}
}

// Parse decodes config YAML strictly over the defaults. Unknown keys are a
// usage error naming the key.
func Parse(data []byte) (Config, error) {
	c := Defaults()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, exitcode.Wrap(exitcode.Usage, fmt.Errorf("invalid config: %w", err))
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Config{}, exitcode.Wrap(exitcode.Usage, errors.New("invalid config: more than one YAML document"))
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Load reads path if it exists; a missing file yields the defaults.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Defaults(), nil
	}
	if err != nil {
		return Config{}, exitcode.Wrap(exitcode.Usage, fmt.Errorf("read config %s: %w", path, err))
	}
	c, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Validate checks value ranges.
func (c Config) Validate() error {
	bad := func(f string, a ...any) error {
		return exitcode.Wrap(exitcode.Usage, fmt.Errorf("invalid config: "+f, a...))
	}
	if c.LLM.MaxRepairAttempts < 0 {
		return bad("llm.max_repair_attempts must be >= 0")
	}
	switch c.Explore.Mode {
	case "random", "swarm", "exhaustive":
	default:
		return bad("explore.mode %q: must be random, swarm, or exhaustive", c.Explore.Mode)
	}
	if c.Explore.Runs < 1 || c.Explore.Depth < 1 {
		return bad("explore.runs and explore.depth must be >= 1")
	}
	if math.IsNaN(c.Explore.FaultRate) || c.Explore.FaultRate < 0 || c.Explore.FaultRate > 1 {
		return bad("explore.fault_rate must be in [0,1]")
	}
	if c.Conform.Runs < 1 || c.Conform.Depth < 1 {
		return bad("conform.runs and conform.depth must be >= 1")
	}
	if c.Freeze.MinRuns < 1 {
		return bad("freeze.min_runs must be >= 1")
	}
	if c.Codegen.PackageDir == "" {
		return bad("codegen.package_dir must not be empty")
	}
	return nil
}

func validProvider(p string) bool {
	if p == "fake" {
		return fakeAllowed
	}
	for _, q := range Providers {
		if p == q {
			return true
		}
	}
	return false
}

// fakeAllowed is true only in binaries built with the e2etest tag.
var fakeAllowed = false

// Env is the subset of the environment consulted by Resolve.
type Env map[string]string

// OSEnv reads the relevant variables from the process environment.
func OSEnv() Env {
	e := Env{}
	for _, k := range []string{"FAULTLINE_LLM_PROVIDER", "FAULTLINE_LLM_MODEL", "FAULTLINE_SEED"} {
		if v, ok := os.LookupEnv(k); ok {
			e[k] = v
		}
	}
	return e
}

// Overrides are values explicitly set on the command line; nil means unset.
type Overrides struct {
	Provider *string
	Model    *string
	Seed     *uint64
}

// Settings is the resolved, immutable configuration for one invocation.
type Settings struct {
	Config
	Seed    uint64
	SeedSet bool
}

// Resolve applies env and flag overrides on top of c.
func Resolve(c Config, env Env, o Overrides) (Settings, error) {
	s := Settings{Config: c}
	if v, ok := env["FAULTLINE_LLM_PROVIDER"]; ok {
		s.LLM.Provider = v
	}
	if v, ok := env["FAULTLINE_LLM_MODEL"]; ok {
		s.LLM.Model = v
	}
	if v, ok := env["FAULTLINE_SEED"]; ok && o.Seed == nil {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return Settings{}, exitcode.Wrap(exitcode.Usage, fmt.Errorf("FAULTLINE_SEED %q: not a uint64", v))
		}
		s.Seed, s.SeedSet = n, true
	}
	if o.Provider != nil {
		s.LLM.Provider = *o.Provider
	}
	if o.Model != nil {
		s.LLM.Model = *o.Model
	}
	if o.Seed != nil {
		s.Seed, s.SeedSet = *o.Seed, true
	}
	if !validProvider(s.LLM.Provider) {
		return Settings{}, exitcode.Wrap(exitcode.Usage, fmt.Errorf("llm provider %q: must be one of %v", s.LLM.Provider, Providers))
	}
	return s, nil
}

// Marshal renders c as YAML.
func Marshal(c Config) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
