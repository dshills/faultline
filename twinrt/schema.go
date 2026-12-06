package twinrt

// ActorSchema describes one actor kind.
type ActorSchema struct {
	Name  string
	Count int
}

// ActionSchema describes one action (§12.1).
type ActionSchema struct {
	Name    string
	Actor   string
	Params  []FieldRef
	Receive string   // channel name, "" if not a receive action
	Returns *TypeRef // nil if no return value
	Atomic  bool
	Refs    []string
}

// Param returns the type of parameter name, or nil.
func (a *ActionSchema) Param(name string) *TypeRef {
	for i := range a.Params {
		if a.Params[i].Name == name {
			return &a.Params[i].Type
		}
	}
	return nil
}

// Schema describes a model (§12.1). Actors, Channels, and Invariants are
// listed in declaration order; they extend the minimal contract so that
// tools can order events and render reports without the IR.
type Schema struct {
	Name       string
	Actions    []ActionSchema
	Types      map[string]TypeRef
	Observe    []string
	Actors     []ActorSchema
	Channels   []string
	Invariants []string
}

// Action returns the named action schema, or nil.
func (s *Schema) Action(name string) *ActionSchema {
	for i := range s.Actions {
		if s.Actions[i].Name == name {
			return &s.Actions[i]
		}
	}
	return nil
}

// Actor returns the named actor schema, or nil.
func (s *Schema) Actor(name string) *ActorSchema {
	for i := range s.Actors {
		if s.Actors[i].Name == name {
			return &s.Actors[i]
		}
	}
	return nil
}

func (s *Schema) actionIndex(name string) int {
	if name == "" {
		return -1
	}
	for i := range s.Actions {
		if s.Actions[i].Name == name {
			return i
		}
	}
	return len(s.Actions)
}

func (s *Schema) actorIndex(name string) int {
	if name == "" {
		return -1
	}
	for i := range s.Actors {
		if s.Actors[i].Name == name {
			return i
		}
	}
	return len(s.Actors)
}

func (s *Schema) channelIndex(name string) int {
	for i, c := range s.Channels {
		if c == name {
			return i
		}
	}
	return len(s.Channels)
}

// compareInstances orders refs by actor declaration order then index, with
// none first.
func (s *Schema) compareInstances(a, b InstanceRef) int {
	if c := cmpInt(s.actorIndex(a.Actor), s.actorIndex(b.Actor)); c != 0 {
		return c
	}
	return cmpInt(a.Index, b.Index)
}

// compareParams compares params in the declaration order of a's action.
func (s *Schema) compareParams(a, b Event) int {
	as := s.Action(a.Action)
	if as == nil || a.Action != b.Action {
		return cmpInt(len(a.Params), len(b.Params))
	}
	for _, p := range as.Params {
		av, aok := a.Params[p.Name]
		bv, bok := b.Params[p.Name]
		switch {
		case !aok && !bok:
			continue
		case !aok:
			return -1
		case !bok:
			return 1
		}
		if c := Compare(av, bv); c != 0 {
			return c
		}
	}
	return 0
}

func (s *Schema) compareMessages(a, b *MessageRef) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	if c := cmpInt(s.channelIndex(a.Channel), s.channelIndex(b.Channel)); c != 0 {
		return c
	}
	if c := s.compareInstances(a.Sender, b.Sender); c != 0 {
		return c
	}
	if c := s.compareInstances(a.Dest, b.Dest); c != 0 {
		return c
	}
	return cmpInt(a.Position, b.Position)
}
