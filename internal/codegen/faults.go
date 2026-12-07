package codegen

import (
	"fmt"
	"strings"
)

// Channels and faults. Crash, restart, partial, global_crash, drop,
// duplicate, and reorder events, their budgets and enabling rules (§6.10),
// and their canonical order (§6.3.3) are implemented by twinrt.Machine;
// codegen emits the effective configuration: which actors may crash (on
// ActorSpec.Crash), which channels message faults apply to, and the
// budgets.

func (g *gen) channels(b *strings.Builder) {
	if len(g.t.Channels) == 0 {
		return
	}
	faulty := map[string]bool{}
	for _, c := range g.t.MessageFaultChannels() {
		faulty[c] = true
	}
	b.WriteString("Channels: []twinrt.ChannelSpec{\n")
	for i := range g.t.Channels {
		c := &g.t.Channels[i]
		fmt.Fprintf(b, "{Name: %q, From: %d, To: %d, Msg: %s, Capacity: %d", c.Name, g.actorNamed(c.From), g.actorNamed(c.To), g.types.ref(c.Message), c.Capacity)
		if c.Ordering != "unordered" {
			b.WriteString(", FIFO: true")
		}
		if faulty[c.Name] {
			b.WriteString(", Faults: true")
		}
		b.WriteString("},\n")
	}
	b.WriteString("},\n")
}

func (g *gen) faults(b *strings.Builder) {
	f := &g.t.Faults
	var parts []string
	add := func(on bool, s string) {
		if on {
			parts = append(parts, s)
		}
	}
	add(f.CrashRestart.MaxPerRun != 0, fmt.Sprintf("CrashBudget: %d", f.CrashRestart.MaxPerRun))
	add(f.PartialWrite.Enabled, "Partial: true")
	add(f.GlobalCrash.Enabled, "GlobalCrash: true")
	add(f.GlobalCrash.MaxPerRun != 0, fmt.Sprintf("GlobalBudget: %d", f.GlobalCrash.MaxPerRun))
	add(f.Messages.Drop, "Drop: true")
	add(f.Messages.Duplicate, "Duplicate: true")
	add(f.Messages.Reorder, "Reorder: true")
	add(f.Messages.MaxPerRun != 0, fmt.Sprintf("MsgBudget: %d", f.Messages.MaxPerRun))
	if len(parts) > 0 {
		fmt.Fprintf(b, "Faults: twinrt.FaultSpec{%s},\n", strings.Join(parts, ", "))
	}
}
