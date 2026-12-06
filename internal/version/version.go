// Package version holds build metadata set with -ldflags.
package version

// Set with -ldflags "-X github.com/dshills/faultline/internal/version.Version=...".
var (
	Version = "dev"
	Commit  = "none"
)
