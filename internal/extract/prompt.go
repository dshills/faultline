// Package extract turns SPEC.md (and an optional PLAN.md) into a Twin IR
// with an LLM (SPEC.md §14): prompt assembly, validation and repair,
// coverage report, and response caching.
package extract

import (
	"embed"
	"fmt"
	"strings"

	"github.com/dshills/faultline/schemas"
)

// PromptVersion identifies the prompt text; it is part of the cache key
// (§14.5). Bump it whenever anything under prompt/ or the assembly below
// changes.
const PromptVersion = "3"

//go:embed prompt/*.md
var promptFS embed.FS

func mustRead(name string) string {
	b, err := promptFS.ReadFile("prompt/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Doc is one input document.
type Doc struct {
	Name string // as used in refs, e.g. "SPEC.md"
	Data []byte
}

// SystemPrompt returns the fixed system prompt: modeling guidance (§14.3),
// the IR reference including the language rules (§6.8.2), and two worked
// examples.
func SystemPrompt() string {
	return strings.Join([]string{
		mustRead("guidance.md"),
		mustRead("ir_reference.md"),
		mustRead("examples.md"),
	}, "\n\n")
}

// NumberLines prefixes each line with its 1-based number ("12: text"), the
// form refs point at.
func NumberLines(data []byte) string {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, "%d: %s\n", i+1, l)
	}
	return b.String()
}

// UserPrompt returns the request with the numbered documents.
func UserPrompt(docs []Doc) string {
	var b strings.Builder
	b.WriteString("Extract the Twin IR for the system described by these documents. Refs must use the file names and line numbers shown.\n")
	for _, d := range docs {
		fmt.Fprintf(&b, "\n%s\n```\n%s```\n", d.Name, NumberLines(d.Data))
	}
	b.WriteString("\nReturn only the IR as a JSON object conforming to the schema.\n")
	return b.String()
}

// RepairPrompt asks for a corrected IR given the previous candidate and its
// diagnostics (§14.2).
func RepairPrompt(docs []Doc, candidate []byte, diagnostics []string) string {
	var b strings.Builder
	b.WriteString(UserPrompt(docs))
	b.WriteString("\nYour previous IR was rejected by the validator.\n\nPrevious IR:\n```json\n")
	b.Write(candidate)
	b.WriteString("\n```\n\nDiagnostics:\n")
	for _, d := range diagnostics {
		b.WriteString("- " + d + "\n")
	}
	b.WriteString("\nReturn a corrected IR as a JSON object that fixes every error. Keep everything that was not wrong.\n")
	return b.String()
}

// Schema returns the IR JSON Schema sent to the provider.
func Schema() []byte { return schemas.IR }
