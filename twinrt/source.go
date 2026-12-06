package twinrt

import "embed"

// SourceFS holds the twinrt source tree, embedded so the CLI can build the
// exploration harness offline (PLAN.md D4, SPEC.md §10.2). Test files are
// filtered out when the copy is written.
//
//go:embed *.go explore/*.go shrink/*.go conform/*.go internal
var SourceFS embed.FS
