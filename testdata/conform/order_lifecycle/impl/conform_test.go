package orders_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dshills/faultline/conformance"
	"github.com/dshills/faultline/twinrt"

	orders "example.com/orderlifecycle/impl"
	twin "example.com/orderlifecycle/internal/faultlinetwin"
)

// adapter drives the in-process implementation (SPEC.md §12.3).
type adapter struct {
	sys   *orders.System
	types map[string]*twinrt.TypeRef // observation path types
}

func newAdapter() *adapter {
	m := twin.New()
	a := &adapter{types: map[string]*twinrt.TypeRef{}}
	for p, v := range m.Observe(m.Init()) {
		a.types[p] = v.Type()
	}
	return a
}

func (a *adapter) Reset(context.Context) error { a.sys = orders.New(); return nil }

func (a *adapter) Apply(_ context.Context, e twinrt.Event) (*twinrt.Value, error) {
	pos := 0
	if e.Message != nil {
		pos = e.Message.Position
	}
	return nil, a.sys.Apply(e.Action, e.Instance.String(), pos)
}

func (a *adapter) Crash(_ context.Context, inst twinrt.InstanceRef) error {
	return a.sys.Crash(inst.String())
}

func (a *adapter) Restart(_ context.Context, inst twinrt.InstanceRef) error {
	return a.sys.Restart(inst.String())
}

func (a *adapter) GlobalCrash(context.Context) error {
	return fmt.Errorf("global crash is not supported")
}

func (a *adapter) Observe(context.Context) (twinrt.Observation, error) {
	obs := twinrt.Observation{}
	for p, v := range a.sys.Observation() {
		t, ok := a.types[p]
		if !ok {
			return nil, fmt.Errorf("twin has no observation path %q", p)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		val, err := twinrt.ParseValue(t, b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		obs[p] = val
	}
	return obs, nil
}

// frozenIR reads the IR hash recorded by `faultline freeze`, so traces
// written by this test name the frozen twin.
func frozenIR(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join("..", ".faultline", "faultline.lock"))
	if err != nil {
		return ""
	}
	var l struct {
		IRSHA256 string `json:"ir_sha256"`
	}
	_ = json.Unmarshal(b, &l)
	return l.IRSHA256
}

func TestConformance(t *testing.T) {
	conformance.Run(t, twin.New(), newAdapter(), conformance.Options{
		Runs: 300, Depth: 30, Seed: 1, IRSHA256: frozenIR(t),
		Unsupported: []twinrt.EventType{twinrt.EventGlobalCrash},
	})
}

// TestUnrelated fails without a FAULTLINE-RESULT line when
// ORDERS_UNRELATED_FAIL is set; Faultline must report that as exit 7.
func TestUnrelated(t *testing.T) {
	if os.Getenv("ORDERS_UNRELATED_FAIL") != "" {
		t.Fatal("unrelated failure")
	}
}
