package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/ir"
)

func (a *App) explainCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "explain <name>",
		Short: "Show an IR element with its spec and plan references",
		Long: `Print an IR element and the spec/plan lines its refs point to. <name> is
an action, invariant, global, actor, channel, type, constant, or actor
state variable (bare var or qualified actor.var). A name matching several
elements is a usage error that lists the candidates.`,
		Example: `  faultline explain Pay
  faultline explain NoShipWithoutPayment
  faultline explain server.wal`,
		Args: cobra.ExactArgs(1),
		RunE: a.run(func(_ *cobra.Command, args []string) error { return a.explain(args[0]) }),
	}
}

// element is one IR declaration that `explain` can show.
type element struct {
	Kind string   `json:"kind"`
	Name string   `json:"name"` // qualified: actor.var for actor state
	Path []string `json:"-"`    // YAML key path to the declaration
	Refs []ir.Ref `json:"-"`
}

// explainSource is one ref with the referenced document lines.
type explainSource struct {
	Ref   string   `json:"ref"`
	Lines []string `json:"lines"`
	Error string   `json:"error,omitempty"`
}

type explainReport struct {
	Kind     string          `json:"kind"`
	Name     string          `json:"name"`
	IR       string          `json:"ir"`
	Refs     []string        `json:"refs"`
	Sources  []explainSource `json:"sources"`
	Location string          `json:"location"`
}

// maxExplainLines caps how many lines of one ref range are printed.
const maxExplainLines = 40

// explain implements `faultline explain <name>` (§5.1). The name is an
// action, invariant, global, actor, channel, type, constant, or actor
// state variable (bare `var` or qualified `actor.var`). A name matching
// several elements is a usage error that lists the candidates.
func (a *App) explain(name string) error {
	path := a.Layout.Twin()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return exitcode.Errorf(exitcode.Usage, "%s does not exist; run `faultline extract` first", path)
	}
	if err != nil {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("read %s: %w", path, err))
	}
	t, err := ir.Parse(data, ir.FormatForPath(path))
	if err != nil {
		return exitcode.Wrap(exitcode.Model, fmt.Errorf("%s: %w", path, err))
	}
	matches := matchElements(t, name)
	switch len(matches) {
	case 0:
		return exitcode.Errorf(exitcode.Usage, "no IR element named %q", name)
	case 1:
	default:
		var c []string
		for _, m := range matches {
			c = append(c, fmt.Sprintf("%s %s", m.Kind, m.Name))
		}
		return exitcode.Errorf(exitcode.Usage, "%q is ambiguous; candidates:\n  %s", name, strings.Join(c, "\n  "))
	}
	el := matches[0]
	frag, err := fragment(data, el.Path)
	if err != nil {
		return exitcode.Wrap(exitcode.Internal, fmt.Errorf("locate %s %s in %s: %w", el.Kind, el.Name, path, err))
	}
	rep := explainReport{Kind: el.Kind, Name: el.Name, IR: frag, Refs: []string{}, Sources: []explainSource{},
		Location: strings.Join(el.Path, ".")}
	for _, r := range el.Refs {
		rep.Refs = append(rep.Refs, r.String())
		rep.Sources = append(rep.Sources, a.sourceLines(r))
	}

	var buf bytes.Buffer
	if a.G.Format == "json" {
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return exitcode.Wrap(exitcode.Internal, err)
		}
	} else {
		_, _ = fmt.Fprintf(&buf, "%s %s  (%s)\n\n", rep.Kind, rep.Name, rep.Location)
		for _, l := range strings.Split(strings.TrimRight(rep.IR, "\n"), "\n") {
			_, _ = fmt.Fprintf(&buf, "  %s\n", l)
		}
		if len(rep.Sources) == 0 {
			_, _ = fmt.Fprintf(&buf, "\nno refs\n")
		}
		for _, s := range rep.Sources {
			_, _ = fmt.Fprintf(&buf, "\n%s\n", s.Ref)
			if s.Error != "" {
				_, _ = fmt.Fprintf(&buf, "  (%s)\n", s.Error)
			}
			for _, l := range s.Lines {
				_, _ = fmt.Fprintf(&buf, "  %s\n", l)
			}
		}
	}
	return a.emit(buf.Bytes())
}

// matchElements returns every element whose name (or, for actor state,
// qualified or bare variable name) equals name, in IR declaration order.
func matchElements(t *ir.Twin, name string) []element {
	var out []element
	add := func(kind, n string, path []string, refs []ir.Ref) {
		out = append(out, element{Kind: kind, Name: n, Path: path, Refs: refs})
	}
	idx := func(i int) string { return fmt.Sprint(i) }
	for _, d := range t.Types {
		if d.Name == name {
			add("type", d.Name, []string{"types", d.Name}, nil)
		}
	}
	for _, c := range t.Constants {
		if c.Name == name {
			add("constant", c.Name, []string{"constants", c.Name}, nil)
		}
	}
	for i, g := range t.Globals {
		if g.Name == name {
			add("global", g.Name, []string{"globals", idx(i)}, g.Refs)
		}
	}
	for i, ac := range t.Actors {
		if ac.Name == name {
			add("actor", ac.Name, []string{"actors", idx(i)}, ac.Refs)
		}
		for j, v := range ac.State {
			if v.Name == name || ac.Name+"."+v.Name == name {
				add("state", ac.Name+"."+v.Name, []string{"actors", idx(i), "state", idx(j)}, v.Refs)
			}
		}
	}
	for i, c := range t.Channels {
		if c.Name == name {
			add("channel", c.Name, []string{"channels", idx(i)}, c.Refs)
		}
	}
	for i, ac := range t.Actions {
		if ac.Name == name {
			add("action", ac.Name, []string{"actions", idx(i)}, ac.Refs)
		}
	}
	for i, inv := range t.Invariants {
		if inv.Name == name {
			add("invariant", inv.Name, []string{"invariants", idx(i)}, inv.Refs)
		}
	}
	return out
}

// fragment renders the YAML subtree of src at path (mapping keys or
// sequence indexes) as YAML, preserving the file's key order. JSON input
// parses as YAML, so this serves both forms.
func fragment(src []byte, path []string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return "", err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return "", errors.New("not a YAML document")
	}
	n := doc.Content[0]
	var key *yaml.Node
	for _, p := range path {
		key = nil
		switch n.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == p {
					key, next = n.Content[i], n.Content[i+1]
					break
				}
			}
			if next == nil {
				return "", fmt.Errorf("key %q not found", p)
			}
			n = next
		case yaml.SequenceNode:
			var i int
			if _, err := fmt.Sscan(p, &i); err != nil || i < 0 || i >= len(n.Content) {
				return "", fmt.Errorf("index %q out of range", p)
			}
			n = n.Content[i]
		default:
			return "", fmt.Errorf("cannot descend into %q", p)
		}
	}
	// Render as block style regardless of the source (JSON is flow style).
	setBlock(n)
	out := n
	if key != nil { // a mapping entry (types, constants): keep its key
		k := *key
		k.Style = 0
		out = &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{&k, n}}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(out); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func setBlock(n *yaml.Node) {
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		n.Style &^= yaml.FlowStyle
	}
	if n.Kind == yaml.ScalarNode && n.Style == yaml.DoubleQuotedStyle && !strings.ContainsAny(n.Value, ":#{}[],&*!|>'\"%@`\n") && n.Tag == "!!str" {
		n.Style = 0
	}
	for _, c := range n.Content {
		setBlock(c)
	}
}

// sourceLines reads the lines a ref points at. The ref's file is resolved
// relative to the project root, falling back to the configured spec or
// plan when the ref uses its base name.
func (a *App) sourceLines(r ir.Ref) explainSource {
	s := explainSource{Ref: r.String(), Lines: []string{}}
	var cands []string
	cands = append(cands, a.Layout.Abs(filepath.FromSlash(r.File)))
	for _, p := range []string{a.SpecPath, a.PlanPath} {
		// Only a bare file name may stand for the configured document.
		if p != "" && !strings.Contains(r.File, "/") && filepath.Base(p) == r.File {
			cands = append(cands, p)
		}
	}
	var data []byte
	var err error
	for _, c := range cands {
		if data, err = os.ReadFile(c); err == nil {
			break
		}
	}
	if err != nil {
		s.Error = fmt.Sprintf("cannot read %s", r.File)
		return s
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	end := r.End
	if end < r.Start {
		end = r.Start
	}
	if r.Start < 1 || r.Start > len(lines) {
		s.Error = fmt.Sprintf("line %d is outside %s (%d lines)", r.Start, r.File, len(lines))
		return s
	}
	if end > len(lines) {
		end = len(lines)
	}
	if end-r.Start+1 > maxExplainLines {
		end = r.Start + maxExplainLines - 1
		s.Error = fmt.Sprintf("showing the first %d lines", maxExplainLines)
	}
	width := len(fmt.Sprint(end))
	for i := r.Start; i <= end; i++ {
		s.Lines = append(s.Lines, fmt.Sprintf("%*d  %s", width, i, lines[i-1]))
	}
	return s
}
