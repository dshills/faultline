// Command adapter is a subprocess conformance adapter for the orders
// implementation: it speaks the JSONL protocol of SPEC.md §12.3 on stdin
// and stdout, one request at a time.
//
// For testing Faultline itself, FAULTLINE_ADAPTER_MODE selects a
// misbehavior: "hang" blocks forever on the first apply while ignoring
// SIGTERM; "exit" exits on the first apply; "badproto" answers hello with
// protocol 2; "spawn" ignores SIGTERM and starts a child process that
// also ignores it (both pids are written to FAULTLINE_ADAPTER_PIDFILE),
// then behaves normally but does not exit when its stdin closes, so only
// SIGKILL stops it; "child" is that child.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	orders "example.com/orderlifecycle/impl"
)

type request struct {
	ID       int64           `json:"id"`
	Op       string          `json:"op"`
	Protocol int             `json:"protocol"`
	Event    json.RawMessage `json:"event"`
	Instance string          `json:"instance"`
}

type event struct {
	Type     string `json:"type"`
	Instance string `json:"instance"`
	Action   string `json:"action"`
	Message  *struct {
		Position int `json:"position"`
	} `json:"message"`
}

func main() {
	mode := os.Getenv("FAULTLINE_ADAPTER_MODE")
	switch mode {
	case "child":
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(time.Hour)
		return
	case "spawn":
		signal.Ignore(syscall.SIGTERM)
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "FAULTLINE_ADAPTER_MODE=child")
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "adapter: spawn:", err)
			os.Exit(1)
		}
		if p := os.Getenv("FAULTLINE_ADAPTER_PIDFILE"); p != "" {
			_ = os.WriteFile(p, []byte(strconv.Itoa(os.Getpid())+" "+strconv.Itoa(child.Process.Pid)+"\n"), 0o644)
		}
	}

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<26)
	out := bufio.NewWriter(os.Stdout)
	sys := orders.New()
	reply := func(id int64, fields map[string]any) {
		fields["id"] = id
		b, _ := json.Marshal(fields)
		_, _ = out.Write(append(b, '\n'))
		_ = out.Flush()
	}
	fail := func(id int64, err error) { reply(id, map[string]any{"ok": false, "error": err.Error()}) }
	for in.Scan() {
		var req request
		if err := json.Unmarshal(in.Bytes(), &req); err != nil {
			fmt.Fprintln(os.Stderr, "adapter: bad request:", err)
			os.Exit(2)
		}
		switch req.Op {
		case "hello":
			proto := 1
			if mode == "badproto" {
				proto = 2
			}
			reply(req.ID, map[string]any{"ok": true, "protocol": proto, "unsupported": []string{}})
		case "reset":
			sys = orders.New()
			reply(req.ID, map[string]any{"ok": true})
		case "apply":
			switch mode {
			case "hang":
				signal.Ignore(syscall.SIGTERM)
				time.Sleep(time.Hour)
			case "exit":
				os.Exit(3)
			}
			var ev event
			if err := json.Unmarshal(req.Event, &ev); err != nil {
				fail(req.ID, err)
				continue
			}
			pos := 0
			if ev.Message != nil {
				pos = ev.Message.Position
			}
			if err := sys.Apply(ev.Action, ev.Instance, pos); err != nil {
				fail(req.ID, err)
				continue
			}
			reply(req.ID, map[string]any{"ok": true, "value": nil})
		case "crash":
			if err := sys.Crash(req.Instance); err != nil {
				fail(req.ID, err)
				continue
			}
			reply(req.ID, map[string]any{"ok": true})
		case "restart":
			if err := sys.Restart(req.Instance); err != nil {
				fail(req.ID, err)
				continue
			}
			reply(req.ID, map[string]any{"ok": true})
		case "observe":
			reply(req.ID, map[string]any{"ok": true, "observation": sys.Observation()})
		default:
			fail(req.ID, fmt.Errorf("unsupported op %q", req.Op))
		}
	}
	if mode == "spawn" {
		time.Sleep(time.Hour)
	}
}
