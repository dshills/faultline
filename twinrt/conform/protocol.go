package conform

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/dshills/faultline/twinrt"
)

// ProtocolVersion is the subprocess adapter protocol number (§12.3).
const ProtocolVersion = 1

// MaxLineBytes bounds one response line.
const MaxLineBytes = 64 << 20

// Errors reported by the subprocess client. Every failed call ends the
// session; the error text becomes the report's adapter error message.
var (
	// ErrTimeout: no response within the call's deadline. The client has
	// called kill.
	ErrTimeout = errors.New("adapter step timed out")
	// ErrProtocol: a malformed line, a mismatched id, a wrong protocol
	// number, a value that does not fit the twin's types, or process exit.
	ErrProtocol = errors.New("adapter protocol error")
	// ErrNotOK: the adapter answered {"ok":false,"error":...}.
	ErrNotOK = errors.New("adapter reported an error")
)

// Request is one JSONL request line (§12.3).
type Request struct {
	ID       int64           `json:"id"`
	Op       string          `json:"op"`
	Protocol int             `json:"protocol,omitempty"`
	Twin     string          `json:"twin,omitempty"`
	IRSHA256 string          `json:"ir_sha256,omitempty"`
	Event    json.RawMessage `json:"event,omitempty"`
	Instance string          `json:"instance,omitempty"`
}

// Response is one JSONL response line (§12.3). Fields not used by an op
// are ignored.
type Response struct {
	ID          *int64                     `json:"id"`
	OK          *bool                      `json:"ok"`
	Error       string                     `json:"error,omitempty"`
	Protocol    *int                       `json:"protocol,omitempty"`
	Unsupported []string                   `json:"unsupported,omitempty"`
	Value       json.RawMessage            `json:"value,omitempty"`
	Observation map[string]json.RawMessage `json:"observation,omitempty"`
}

// Client speaks the subprocess adapter protocol over a pair of pipes. It
// implements Adapter. Requests are sent one at a time; each waits for its
// response until the call's context is done, at which point the client
// calls kill and fails with ErrTimeout. After any failure every later call
// fails immediately. Client never starts or signals processes itself:
// kill is supplied by the owner of the process (the harness).
type Client struct {
	m        twinrt.Model
	schema   twinrt.Schema
	obsTypes map[string]*twinrt.TypeRef

	w         io.Writer
	kill      func()
	killOnce  sync.Once
	lines     chan lineResult
	done      chan struct{}
	closeOnce sync.Once

	nextID int64
	broken error
}

type lineResult struct {
	line []byte
	err  error
}

// NewClient returns a client that writes requests to w and reads responses
// from r. Values are decoded with the types of model m: return values by
// the action's declared return type, observation paths by the types of
// m.Observe(m.Init()). kill (may be nil) is called at most once, when a
// call times out or the protocol is violated.
func NewClient(m twinrt.Model, r io.Reader, w io.Writer, kill func()) *Client {
	c := &Client{
		m:        m,
		schema:   m.Describe(),
		obsTypes: map[string]*twinrt.TypeRef{},
		w:        w,
		kill:     kill,
		lines:    make(chan lineResult),
		done:     make(chan struct{}),
	}
	for p, v := range m.Observe(m.Init()) {
		c.obsTypes[p] = v.Type()
	}
	go c.readLoop(r)
	return c
}

// Close stops the client's reader goroutine once the reader returns or the
// next line arrives. It does not kill the process.
func (c *Client) Close() {
	c.closeOnce.Do(func() { close(c.done) })
}

func (c *Client) readLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(br)
		select {
		case c.lines <- lineResult{line: line, err: err}:
		case <-c.done:
			return
		}
		if err != nil {
			return
		}
	}
}

// readLine reads one '\n'-terminated line (without the terminator and an
// optional '\r'), bounded by MaxLineBytes.
func readLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > MaxLineBytes {
			return nil, fmt.Errorf("%w: response line longer than %d bytes", ErrProtocol, MaxLineBytes)
		}
		switch {
		case err == nil:
			buf = bytes.TrimSuffix(buf[:len(buf)-1], []byte("\r"))
			return buf, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(buf) > 0 {
				return nil, fmt.Errorf("%w: adapter exited mid-line (unterminated response %q)", ErrProtocol, truncate(buf))
			}
			return nil, fmt.Errorf("%w: adapter closed its output (process exited?)", ErrProtocol)
		default:
			return nil, fmt.Errorf("%w: reading adapter output: %w", ErrProtocol, err)
		}
	}
}

func truncate(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

// fail marks the client broken; kill reports whether the process should be
// killed as well.
func (c *Client) fail(err error, kill bool) error {
	if c.broken == nil {
		c.broken = err
	}
	if kill && c.kill != nil {
		c.killOnce.Do(c.kill)
	}
	return err
}

// roundTrip sends req (assigning its id) and returns the validated
// response.
func (c *Client) roundTrip(ctx context.Context, req Request) (*Response, error) {
	if c.broken != nil {
		return nil, fmt.Errorf("adapter unusable after earlier failure: %w", c.broken)
	}
	c.nextID++
	req.ID = c.nextID
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil { // Encode appends '\n'
		return nil, c.fail(fmt.Errorf("encode %s request: %w", req.Op, err), true)
	}
	if err := ctx.Err(); err != nil {
		return nil, c.fail(fmt.Errorf("%w: %s request not sent: %w", ErrTimeout, req.Op, err), true)
	}
	wrote := make(chan error, 1)
	go func() {
		_, err := c.w.Write(buf.Bytes())
		wrote <- err
	}()
	select {
	case err := <-wrote:
		if err != nil {
			return nil, c.fail(fmt.Errorf("%w: writing %s request: %w", ErrProtocol, req.Op, err), true)
		}
	case <-ctx.Done():
		return nil, c.fail(fmt.Errorf("%w: %s request could not be written in time", ErrTimeout, req.Op), true)
	}
	var lr lineResult
	select {
	case lr = <-c.lines:
	case <-ctx.Done():
		return nil, c.fail(fmt.Errorf("%w: no response to %s (id %d) in time", ErrTimeout, req.Op, req.ID), true)
	}
	if lr.err != nil {
		return nil, c.fail(fmt.Errorf("%s (id %d): %w", req.Op, req.ID, lr.err), true)
	}
	var resp Response
	if err := json.Unmarshal(lr.line, &resp); err != nil {
		return nil, c.fail(fmt.Errorf("%w: malformed response to %s: %w: %q", ErrProtocol, req.Op, err, truncate(lr.line)), true)
	}
	switch {
	case resp.ID == nil || resp.OK == nil:
		return nil, c.fail(fmt.Errorf("%w: response to %s lacks \"id\" or \"ok\": %q", ErrProtocol, req.Op, truncate(lr.line)), true)
	case *resp.ID != req.ID:
		return nil, c.fail(fmt.Errorf("%w: response id %d does not match request id %d (%s)", ErrProtocol, *resp.ID, req.ID, req.Op), true)
	case !*resp.OK:
		msg := resp.Error
		if msg == "" {
			msg = "(no error text)"
		}
		return nil, c.fail(fmt.Errorf("%w: %s: %s", ErrNotOK, req.Op, msg), false)
	}
	return &resp, nil
}

// Hello performs the handshake (always the first request) and returns the
// event types the adapter declares unsupported.
func (c *Client) Hello(ctx context.Context, irSHA256 string) ([]twinrt.EventType, error) {
	resp, err := c.roundTrip(ctx, Request{Op: "hello", Protocol: ProtocolVersion, Twin: c.m.Name(), IRSHA256: irSHA256})
	if err != nil {
		return nil, err
	}
	if resp.Protocol == nil || *resp.Protocol != ProtocolVersion {
		got := "none"
		if resp.Protocol != nil {
			got = fmt.Sprint(*resp.Protocol)
		}
		return nil, c.fail(fmt.Errorf("%w: adapter speaks protocol %s, want %d", ErrProtocol, got, ProtocolVersion), true)
	}
	out := make([]twinrt.EventType, 0, len(resp.Unsupported))
	for _, u := range resp.Unsupported {
		t := twinrt.EventType(u)
		if !knownEventType(t) {
			return nil, c.fail(fmt.Errorf("%w: hello declares unknown event type %q unsupported", ErrProtocol, u), true)
		}
		out = append(out, t)
	}
	return out, nil
}

func knownEventType(t twinrt.EventType) bool {
	switch t {
	case twinrt.EventAction, twinrt.EventGuardError:
		return true
	}
	for _, f := range twinrt.FaultOrder {
		if f == t {
			return true
		}
	}
	return false
}

// Reset implements Adapter.
func (c *Client) Reset(ctx context.Context) error {
	_, err := c.roundTrip(ctx, Request{Op: "reset"})
	return err
}

// Apply implements Adapter. The event is sent without choices.
func (c *Client) Apply(ctx context.Context, e twinrt.Event) (*twinrt.Value, error) {
	raw, err := e.WithoutChoices().MarshalJSON()
	if err != nil {
		return nil, c.fail(fmt.Errorf("encode event %s: %w", e.String(), err), true)
	}
	resp, err := c.roundTrip(ctx, Request{Op: "apply", Event: raw})
	if err != nil {
		return nil, err
	}
	null := len(resp.Value) == 0 || bytes.Equal(bytes.TrimSpace(resp.Value), []byte("null"))
	as := c.schema.Action(e.Action)
	if as == nil || as.Returns == nil {
		if !null {
			return nil, c.fail(fmt.Errorf("%w: apply %s returned a value but the action declares no return type", ErrProtocol, e.Action), true)
		}
		return nil, nil
	}
	if null {
		return nil, nil // compared as a missing return value
	}
	v, err := twinrt.ParseValue(as.Returns, resp.Value)
	if err != nil {
		return nil, c.fail(fmt.Errorf("%w: apply %s return value: %w", ErrProtocol, e.Action, err), true)
	}
	return &v, nil
}

// Crash implements Adapter.
func (c *Client) Crash(ctx context.Context, inst twinrt.InstanceRef) error {
	_, err := c.roundTrip(ctx, Request{Op: "crash", Instance: inst.String()})
	return err
}

// Restart implements Adapter.
func (c *Client) Restart(ctx context.Context, inst twinrt.InstanceRef) error {
	_, err := c.roundTrip(ctx, Request{Op: "restart", Instance: inst.String()})
	return err
}

// GlobalCrash implements Adapter.
func (c *Client) GlobalCrash(ctx context.Context) error {
	_, err := c.roundTrip(ctx, Request{Op: "global_crash"})
	return err
}

// Observe implements Adapter. Paths outside the twin's observable
// projection are a protocol error (they cannot be typed).
func (c *Client) Observe(ctx context.Context) (twinrt.Observation, error) {
	resp, err := c.roundTrip(ctx, Request{Op: "observe"})
	if err != nil {
		return nil, err
	}
	if resp.Observation == nil {
		return nil, c.fail(fmt.Errorf("%w: observe response has no \"observation\" object", ErrProtocol), true)
	}
	out := make(twinrt.Observation, len(resp.Observation))
	for p, raw := range resp.Observation {
		t, ok := c.obsTypes[p]
		if !ok || t == nil {
			return nil, c.fail(fmt.Errorf("%w: observation path %q is not observable in twin %s", ErrProtocol, p, c.m.Name()), true)
		}
		v, err := twinrt.ParseValue(t, raw)
		if err != nil {
			return nil, c.fail(fmt.Errorf("%w: observation %s: %w", ErrProtocol, p, err), true)
		}
		out[p] = v
	}
	return out, nil
}
