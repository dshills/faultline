package ir

import (
	"bytes"
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// Write serializes t as YAML in the fixed field order of §6.2, so
// regenerated files diff cleanly. Omitted optional values stay omitted
// (atomic is written only when false); the faults section is omitted when
// it equals DefaultFaults and otherwise written in full. Multi-line expressions are written as literal block scalars.
// Loading the output yields a Twin equal to t (see Equal).
func Write(t *Twin) ([]byte, error) {
	root := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{yamlNode(buildForm(t, formOptions{}))}}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, fmt.Errorf("encode twin %s: %w", t.Name, err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode twin %s: %w", t.Name, err)
	}
	return b.Bytes(), nil
}

// WriteJSON serializes t as indented JSON with the same structure and key
// order as Write. The output loads (FormatJSON) to a Twin equal to t.
func WriteJSON(t *Twin) []byte {
	var b bytes.Buffer
	writeJSONForm(&b, buildForm(t, formOptions{}), false, "")
	b.WriteByte('\n')
	return b.Bytes()
}

// Equal reports whether a and b describe the same IR as written, ignoring
// source positions and formatting.
func Equal(a, b *Twin) bool {
	return bytes.Equal(WriteJSON(a), WriteJSON(b))
}

func yamlNode(v any) *yaml.Node {
	switch x := v.(type) {
	case *omap:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if x.flow {
			n.Style = yaml.FlowStyle
		}
		for i, k := range x.keys {
			n.Content = append(n.Content, strNode(k), yamlNode(x.vals[i]))
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, e := range x {
			n.Content = append(n.Content, yamlNode(e))
		}
		return n
	case flowList:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, e := range x {
			n.Content = append(n.Content, yamlNode(e))
		}
		return n
	case string:
		return strNode(x)
	case text:
		if isMultiline(string(x)) {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.LiteralStyle, Value: string(x) + "\n"}
		}
		return strNode(string(x))
	case rawText:
		if isMultiline(string(x)) {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.LiteralStyle, Value: string(x)}
		}
		return strNode(string(x))
	case quoted:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: string(x)}
	case int64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(x, 10)}
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(x)}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
}

// strNode returns a string scalar. If the plain form of s would resolve to
// something other than a string under the IR resolver (or is otherwise
// ambiguous), it is double-quoted; the encoder adds quoting for any other
// plain-unsafe string.
func strNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if s == "" || s == "true" || s == "false" || s == "null" || intRE.MatchString(s) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}
