// Package schemas embeds the published JSON schemas (SPEC.md §15.2) so the
// CLI can send the IR schema to the LLM and validate reports.
package schemas

import _ "embed"

// IR is the Twin IR JSON Schema (ir.schema.json).
//
//go:embed ir.schema.json
var IR []byte

// Trace is the trace file JSON Schema (trace.schema.json).
//
//go:embed trace.schema.json
var Trace []byte

// Report is the JSON report schema (report.schema.json). It references
// trace.schema.json for events.
//
//go:embed report.schema.json
var Report []byte
