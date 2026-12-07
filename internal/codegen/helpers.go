package codegen

import "sort"

// runtimeHelpers is the explicit allow-list of twinrt identifiers that
// generated code may reference (SPEC.md §17; PLAN.md Phase 13 security
// check (c)). Package-level identifiers are listed by name; fields and
// methods as "Type.Name". TestGeneratedRuntimeAllowList type-checks every
// golden file and every reference-model output and fails on a reference
// to anything else, so adding an emitter that reaches a new twinrt API is
// a deliberate, reviewed change to this list.
//
// None of these grants I/O: they are value constructors and operations,
// the model schema literals the Machine interprets, and the *Exec
// operations an effect or guard uses to read and write the state store.
var runtimeHelpers = map[string]bool{
	// Package-level types used in signatures and schema literals.
	"ActionSpec":    true,
	"ActorSpec":     true,
	"ChannelSpec":   true,
	"Exec":          true,
	"FaultSpec":     true,
	"FieldRef":      true,
	"InvariantSpec": true,
	"Model":         true,
	"ModelSpec":     true,
	"TypeRef":       true,
	"Value":         true,
	"VarSpec":       true,

	// Package-level functions and constants.
	"Bool":         true,
	"BoolType":     true,
	"EnumAt":       true,
	"EnumType":     true,
	"Equal":        true,
	"Int":          true,
	"IntType":      true,
	"MapType":      true,
	"NewMachine":   true,
	"OptType":      true,
	"Record":       true,
	"RecordType":   true,
	"RefType":      true,
	"RuntimeMajor": true,
	"SeqType":      true,
	"SetType":      true,
	"Some":         true,
	"Zero":         true,

	// Schema literal fields (schema.go, state.go, faults.go).
	"ModelSpec.Name":       true,
	"ModelSpec.Globals":    true,
	"ModelSpec.Actors":     true,
	"ModelSpec.Actions":    true,
	"ModelSpec.Channels":   true,
	"ModelSpec.Invariants": true,
	"ModelSpec.Terminal":   true,
	"ModelSpec.Faults":     true,
	"ModelSpec.Observe":    true,
	"ModelSpec.Types":      true,

	"VarSpec.Name":    true,
	"VarSpec.Type":    true,
	"VarSpec.Durable": true,
	"VarSpec.Init":    true,

	"ActorSpec.Name":      true,
	"ActorSpec.Count":     true,
	"ActorSpec.Crash":     true,
	"ActorSpec.OnRestart": true,
	"ActorSpec.State":     true,

	"ActionSpec.Name":    true,
	"ActionSpec.Actor":   true,
	"ActionSpec.Params":  true,
	"ActionSpec.Receive": true,
	"ActionSpec.Atomic":  true,
	"ActionSpec.Returns": true,
	"ActionSpec.Guard":   true,
	"ActionSpec.Effect":  true,
	"ActionSpec.Refs":    true,

	"ChannelSpec.Name":     true,
	"ChannelSpec.From":     true,
	"ChannelSpec.To":       true,
	"ChannelSpec.Msg":      true,
	"ChannelSpec.Capacity": true,
	"ChannelSpec.FIFO":     true,
	"ChannelSpec.Faults":   true,

	"FaultSpec.CrashBudget":  true,
	"FaultSpec.GlobalCrash":  true,
	"FaultSpec.GlobalBudget": true,
	"FaultSpec.Partial":      true,
	"FaultSpec.Drop":         true,
	"FaultSpec.Duplicate":    true,
	"FaultSpec.Reorder":      true,
	"FaultSpec.MsgBudget":    true,

	"InvariantSpec.Name":  true,
	"InvariantSpec.Refs":  true,
	"InvariantSpec.Check": true,

	"FieldRef.Name": true,
	"FieldRef.Type": true,

	"TypeRef.Named": true,

	// *Exec state access and operations (expr.go, stmt.go).
	"Exec.V":         true,
	"Exec.P":         true,
	"Exec.M":         true,
	"Exec.Me":        true,
	"Exec.Sender":    true,
	"Exec.Base":      true,
	"Exec.Set":       true,
	"Exec.At":        true,
	"Exec.Add":       true,
	"Exec.Sub":       true,
	"Exec.Mul":       true,
	"Exec.Div":       true,
	"Exec.Mod":       true,
	"Exec.Neg":       true,
	"Exec.Int":       true,
	"Exec.Rng":       true,
	"Exec.Index":     true,
	"Exec.SeqSet":    true,
	"Exec.Head":      true,
	"Exec.Tail":      true,
	"Exec.Append":    true,
	"Exec.Some":      true,
	"Exec.Instances": true,
	"Exec.Type":      true,
	"Exec.Insts":     true,
	"Exec.Each":      true,
	"Exec.Distinct":  true,
	"Exec.All":       true,
	"Exec.Any":       true,
	"Exec.Choose":    true,
	"Exec.Send":      true,
	"Exec.Fail":      true,
	"Exec.Return":    true,

	// Immutable Value operations (expr.go, stmt.go).
	"Value.AsBool":    true,
	"Value.AsInt":     true,
	"Value.IsNone":    true,
	"Value.Len":       true,
	"Value.Field":     true,
	"Value.WithField": true,
	"Value.MapGet":    true,
	"Value.MapSet":    true,
	"Value.MapHas":    true,
	"Value.MapDelete": true,
	"Value.SetAdd":    true,
	"Value.SetHas":    true,
	"Value.SetRemove": true,
}

// RuntimeHelperAllowed reports whether generated code may reference the
// twinrt identifier name ("NewMachine", or "Exec.Set" for a field or
// method).
func RuntimeHelperAllowed(name string) bool { return runtimeHelpers[name] }

// RuntimeHelpers returns the allow-list, sorted.
func RuntimeHelpers() []string {
	out := make([]string, 0, len(runtimeHelpers))
	for k := range runtimeHelpers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
