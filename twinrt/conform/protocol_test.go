package conform_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/conform"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

func hello(t *testing.T, c *conform.Client) []twinrt.EventType {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	u, err := c.Hello(ctx, twin.IRSHA256)
	if err != nil {
		t.Fatalf("hello: %v", err)
	}
	return u
}

func TestSubprocessPass(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	impl := newImpl(m, 2)
	srv := newServer(impl)
	srv.unsup = []string{"global_crash"}
	c := srv.client(m)
	defer c.Close()
	unsup := hello(t, c)
	if len(unsup) != 1 || unsup[0] != twinrt.EventGlobalCrash {
		t.Fatalf("unsupported %v", unsup)
	}
	o := opts(100, 20, 4)
	o.Unsupported = unsup
	rep := run(t, m, c, o)
	if rep.Result != conform.ResultPass || rep.RunsCompleted != 100 {
		t.Fatalf("report %s", mustJSON(t, rep))
	}
	if rep.Coverage.Faults["global_crash"] != 0 {
		t.Fatal("global_crash generated although unsupported")
	}
	for _, cl := range impl.callsSnapshot() {
		if cl.op == "global_crash" {
			t.Fatal("global_crash sent")
		}
	}
	if srv.wasKilled() {
		t.Fatal("killed on success")
	}
}

// TestSubprocessMatchesGoAdapter: the same seed and implementation give the
// same report (and shrunk divergence trace) through both adapter forms.
func TestSubprocessMatchesGoAdapter(t *testing.T) {
	report := func(sub bool) string {
		m := fakemodel.NewReg(fakemodel.DefaultReg())
		impl := newImpl(m, 2)
		impl.incBug = 6
		var a conform.Adapter = impl
		if sub {
			srv := newServer(impl)
			c := srv.client(m)
			defer c.Close()
			hello(t, c)
			a = c
		}
		rep := run(t, m, a, opts(300, 30, 21))
		if rep.Result != conform.ResultDivergence || !rep.Divergence.Shrunk {
			t.Fatalf("sub=%v report %s", sub, mustJSON(t, rep))
		}
		return mustJSON(t, rep)
	}
	if g, s := report(false), report(true); g != s {
		t.Fatalf("reports differ:\ngo:  %s\nsub: %s", g, s)
	}
}

func TestSubprocessFaults(t *testing.T) {
	tests := []struct {
		name    string
		op      string
		n       int
		fault   fault
		msg     string
		timeout bool
		kill    bool
	}{
		{"timeout", "apply", 3, faultTimeout, "did not return within the step timeout", true, true},
		{"non-ok", "observe", 2, faultNotOK, "injected failure", false, false},
		{"malformed", "reset", 2, faultMalformed, "malformed response", false, true},
		{"mismatched id", "apply", 1, faultBadID, "does not match request id", false, true},
		{"process exit", "observe", 4, faultEOF, "closed its output", false, true},
		{"missing ok", "reset", 1, faultNoOK, `lacks "id" or "ok"`, false, true},
		{"unknown path", "observe", 3, faultExtraObs, `"cache" is not observable`, false, true},
		{"bad value", "observe", 1, faultBadValue, "observation x", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := fakemodel.NewReg(fakemodel.DefaultReg())
			impl := newImpl(m, 2)
			srv := newServer(impl)
			srv.faultOp, srv.faultN, srv.fault = tt.op, tt.n, tt.fault
			c := srv.client(m)
			defer c.Close()
			hello(t, c)
			o := opts(20, 10, 1)
			o.StepTimeout = 100 * time.Millisecond
			start := time.Now()
			rep := run(t, m, c, o)
			ae := rep.AdapterError
			if rep.Result != conform.ResultAdapterError || ae == nil {
				t.Fatalf("report %s", mustJSON(t, rep))
			}
			if ae.Op != tt.op || ae.Timeout != tt.timeout || !strings.Contains(ae.Message, tt.msg) {
				t.Fatalf("adapter error %+v", ae)
			}
			if tt.timeout {
				if el := time.Since(start); el > 2*time.Second {
					t.Fatalf("timeout took %s", el)
				}
				// The client kills the process from the abandoned call.
				deadline := time.Now().Add(time.Second)
				for !srv.wasKilled() && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if srv.wasKilled() != tt.kill {
				t.Fatalf("killed = %v, want %v", srv.wasKilled(), tt.kill)
			}
			// Every later call fails immediately.
			if err := c.Reset(context.Background()); err == nil {
				t.Fatal("client usable after failure")
			}
		})
	}
}

func TestHelloErrors(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())

	srv := newServer(newImpl(m, 2))
	srv.protocol = 2
	c := srv.client(m)
	_, err := c.Hello(context.Background(), "abc")
	if !errors.Is(err, conform.ErrProtocol) || !strings.Contains(err.Error(), "protocol 2") || !srv.wasKilled() {
		t.Fatalf("wrong protocol: %v killed=%v", err, srv.wasKilled())
	}
	c.Close()

	srv = newServer(newImpl(m, 2))
	srv.unsup = []string{"teleport"}
	c = srv.client(m)
	if _, err := c.Hello(context.Background(), "abc"); !errors.Is(err, conform.ErrProtocol) {
		t.Fatalf("unknown unsupported type: %v", err)
	}
	c.Close()

	srv = newServer(newImpl(m, 2))
	srv.faultOp, srv.faultN, srv.fault = "hello", 1, faultEOF
	c = srv.client(m)
	if _, err := c.Hello(context.Background(), "abc"); !errors.Is(err, conform.ErrProtocol) {
		t.Fatalf("exit during hello: %v", err)
	}
	c.Close()

	srv = newServer(newImpl(m, 2))
	srv.faultOp, srv.faultN, srv.fault = "hello", 1, faultTimeout
	c = srv.client(m)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Hello(ctx, "abc"); !errors.Is(err, conform.ErrTimeout) || !srv.wasKilled() {
		t.Fatalf("hello timeout: %v", err)
	}
	c.Close()
}

func TestClientDecoding(t *testing.T) {
	m := fakemodel.NewReg(fakemodel.DefaultReg())
	srv := newServer(newImpl(m, 2))
	srv.faultOp, srv.faultN, srv.fault = "apply", 3, faultValue
	c := srv.client(m)
	defer c.Close()
	hello(t, c)
	ctx := context.Background()
	if err := c.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	inc := twinrt.Event{Type: twinrt.EventAction, Instance: twinrt.InstanceRef{Actor: "node"}, Action: "Inc",
		Params: map[string]twinrt.Value{"by": twinrt.Int(m.ByType(), 2)}}
	v, err := c.Apply(ctx, inc)
	if err != nil || v == nil || v.AsInt() != 2 {
		t.Fatalf("inc: %v %v", v, err)
	}
	flip := twinrt.Event{Type: twinrt.EventAction, Instance: twinrt.InstanceRef{Actor: "node"}, Action: "Flip",
		Choices: []twinrt.Value{twinrt.Int(twinrt.IntType(0, 1), 1)}}
	v, err = c.Apply(ctx, flip) // choices are stripped before sending
	if err != nil || v != nil {
		t.Fatalf("flip: %v %v", v, err)
	}
	obs, err := c.Observe(ctx)
	if err != nil || obs["x"].AsInt() != 0 || !obs["node#1.up"].AsBool() {
		t.Fatalf("observe: %v %v", obs, err)
	}
	// The third apply answers a value for Flip, which declares no return.
	if _, err := c.Apply(ctx, flip); !errors.Is(err, conform.ErrProtocol) || !strings.Contains(err.Error(), "declares no return type") {
		t.Fatalf("value without return type: %v", err)
	}
}
