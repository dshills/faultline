package conform_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/conform"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

// regImpl is a Go "implementation" of fakemodel.Reg with injectable bugs
// and adapter failures.
type regImpl struct {
	model *fakemodel.Reg
	nodes int

	// Bugs (-1 disables).
	incBug  int64 // an Inc that would set x to incBug leaves x unchanged
	retBug  int64 // an Inc that sets x to retBug returns retBug-1
	initX   int64 // initial x (0 is correct)
	flipTo  int64 // Flip sets x to this; -1 alternates 0,1,0,...
	flips   int64
	failOn  string // op whose failOnN-th call returns an error
	failOnN int
	blockOn int // the blockOn-th Apply blocks, ignoring ctx (0 disables)
	release chan struct{}

	x  int64
	up []bool

	mu      sync.Mutex
	calls   []call
	applies int
	counts  map[string]int
	blocked time.Time // when the blocking call started
}

type call struct {
	op string
	at time.Time
}

func newImpl(m *fakemodel.Reg, nodes int) *regImpl {
	return &regImpl{model: m, nodes: nodes, incBug: -1, retBug: -1, flipTo: -1, release: make(chan struct{}), counts: map[string]int{}}
}

func (r *regImpl) record(op string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call{op: op, at: time.Now()})
	r.counts[op]++
	if op == r.failOn && r.counts[op] == r.failOnN {
		return fmt.Errorf("injected %s failure", op)
	}
	return nil
}

func (r *regImpl) callsSnapshot() []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]call(nil), r.calls...)
}

func (r *regImpl) Reset(context.Context) error {
	if err := r.record("reset"); err != nil {
		return err
	}
	r.x = r.initX
	r.flips = 0
	r.up = make([]bool, r.nodes)
	for i := range r.up {
		r.up[i] = true
	}
	return nil
}

func (r *regImpl) Apply(_ context.Context, e twinrt.Event) (*twinrt.Value, error) {
	if err := r.record("apply"); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.applies++
	block := r.blockOn > 0 && r.applies == r.blockOn
	if block {
		r.blocked = time.Now()
	}
	r.mu.Unlock()
	if block {
		<-r.release // ignores ctx on purpose
	}
	if len(e.Choices) != 0 || e.NumChoices() != 0 {
		return nil, errors.New("adapter received choices")
	}
	switch e.Action {
	case "Inc":
		n := r.x + e.Params["by"].AsInt()
		ret := n
		if n == r.retBug {
			ret = n - 1
		}
		if n != r.incBug {
			r.x = n
		}
		v := twinrt.Int(r.model.XType(), ret)
		return &v, nil
	case "Flip":
		c := r.flipTo
		if c < 0 {
			c = r.flips % 2
		}
		r.flips++
		r.x = c
		return nil, nil
	}
	return nil, fmt.Errorf("unknown action %s", e.Action)
}

func (r *regImpl) Crash(_ context.Context, inst twinrt.InstanceRef) error {
	if err := r.record("crash"); err != nil {
		return err
	}
	r.up[inst.Index] = false
	return nil
}

func (r *regImpl) Restart(_ context.Context, inst twinrt.InstanceRef) error {
	if err := r.record("restart"); err != nil {
		return err
	}
	r.up[inst.Index] = true
	return nil
}

func (r *regImpl) GlobalCrash(context.Context) error {
	if err := r.record("global_crash"); err != nil {
		return err
	}
	r.x = 0
	for i := range r.up {
		r.up[i] = false
	}
	return nil
}

func (r *regImpl) Observe(context.Context) (twinrt.Observation, error) {
	if err := r.record("observe"); err != nil {
		return nil, err
	}
	o := twinrt.Observation{"x": twinrt.Int(r.model.XType(), r.x)}
	for i, u := range r.up {
		o["node#"+strconv.Itoa(i)+".up"] = twinrt.Bool(u)
	}
	return o, nil
}

// fault is a protocol misbehavior injected by fakeServer.
type fault string

const (
	faultNone      fault = ""
	faultTimeout   fault = "timeout"   // never answer
	faultNotOK     fault = "notok"     // {"ok":false}
	faultMalformed fault = "malformed" // not JSON
	faultBadID     fault = "badid"     // id+1
	faultEOF       fault = "eof"       // exit (close stdout)
	faultNoOK      fault = "nook"      // id only
	faultExtraObs  fault = "extraobs"  // observation with an unknown path
	faultBadValue  fault = "badvalue"  // observation value out of range
	faultValue     fault = "value"     // "value":1 regardless of the action
)

// fakeServer is an in-memory subprocess adapter serving a regImpl over
// the JSONL protocol.
type fakeServer struct {
	impl     *regImpl
	schema   twinrt.Schema
	protocol int
	unsup    []string
	faultOp  string // op to misbehave on
	faultN   int    // on its faultN-th occurrence
	fault    fault

	reqR  *io.PipeReader
	reqW  *io.PipeWriter
	respR *io.PipeReader
	respW *io.PipeWriter

	mu     sync.Mutex
	killed bool
	seen   map[string]int
	done   chan struct{}
}

func newServer(impl *regImpl) *fakeServer {
	s := &fakeServer{impl: impl, schema: impl.model.Describe(), protocol: conform.ProtocolVersion, seen: map[string]int{}, done: make(chan struct{})}
	s.reqR, s.reqW = io.Pipe()
	s.respR, s.respW = io.Pipe()
	go s.serve()
	return s
}

func (s *fakeServer) kill() {
	s.mu.Lock()
	s.killed = true
	s.mu.Unlock()
	_ = s.respW.CloseWithError(io.EOF)
	_ = s.reqR.CloseWithError(errors.New("killed"))
}

func (s *fakeServer) wasKilled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.killed
}

func (s *fakeServer) client(m twinrt.Model) *conform.Client {
	return conform.NewClient(m, s.respR, s.reqW, s.kill)
}

func (s *fakeServer) serve() {
	defer close(s.done)
	sc := bufio.NewScanner(s.reqR)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	ctx := context.Background()
	for sc.Scan() {
		var req conform.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		s.mu.Lock()
		s.seen[req.Op]++
		n := s.seen[req.Op]
		s.mu.Unlock()
		resp := map[string]any{"id": req.ID, "ok": true}
		var err error
		switch req.Op {
		case "hello":
			resp["protocol"] = s.protocol
			resp["unsupported"] = s.unsup
		case "reset":
			err = s.impl.Reset(ctx)
		case "apply":
			var ev twinrt.Event
			ev, err = twinrt.ParseEvent(&s.schema, req.Event)
			if err == nil {
				var v *twinrt.Value
				v, err = s.impl.Apply(ctx, ev)
				if v != nil {
					resp["value"] = v
				} else {
					resp["value"] = nil
				}
			}
		case "crash", "restart":
			var inst twinrt.InstanceRef
			inst, err = twinrt.ParseInstanceRef(req.Instance)
			if err == nil {
				if req.Op == "crash" {
					err = s.impl.Crash(ctx, inst)
				} else {
					err = s.impl.Restart(ctx, inst)
				}
			}
		case "global_crash":
			err = s.impl.GlobalCrash(ctx)
		case "observe":
			var o twinrt.Observation
			o, err = s.impl.Observe(ctx)
			resp["observation"] = o
		default:
			err = fmt.Errorf("unknown op %q", req.Op)
		}
		if err != nil {
			resp = map[string]any{"id": req.ID, "ok": false, "error": err.Error()}
		}
		var line []byte
		f := faultNone
		if req.Op == s.faultOp && n == s.faultN {
			f = s.fault
		}
		switch f {
		case faultTimeout:
			continue
		case faultNotOK:
			line, _ = json.Marshal(map[string]any{"id": req.ID, "ok": false, "error": "injected failure"})
		case faultMalformed:
			line = []byte(`{"id":` + strconv.FormatInt(req.ID, 10) + `,"ok":tru`)
		case faultBadID:
			resp["id"] = req.ID + 1
			line, _ = json.Marshal(resp)
		case faultNoOK:
			line, _ = json.Marshal(map[string]any{"id": req.ID})
		case faultExtraObs:
			line = []byte(`{"id":` + strconv.FormatInt(req.ID, 10) + `,"ok":true,"observation":{"cache":1}}`)
		case faultBadValue:
			line = []byte(`{"id":` + strconv.FormatInt(req.ID, 10) + `,"ok":true,"observation":{"x":true}}`)
		case faultValue:
			resp["value"] = 1
			line, _ = json.Marshal(resp)
		case faultEOF:
			_ = s.respW.Close()
			return
		default:
			line, _ = json.Marshal(resp)
		}
		if _, err := s.respW.Write(append(line, '\n')); err != nil {
			return
		}
	}
}
