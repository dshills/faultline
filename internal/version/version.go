// Package version holds build metadata. Release builds set it with
// -ldflags; a binary installed with `go install ...@vX.Y.Z` falls back to
// the module version and VCS revision Go records in the binary.
package version

import "runtime/debug"

// Set with -ldflags "-X github.com/dshills/faultline/internal/version.Version=...".
var (
	Version = "dev"
	Commit  = "none"
)

func init() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}
	Version, Commit = resolve(Version, Commit, info)
}

// resolve fills in a version or commit not set by -ldflags from build info.
func resolve(version, commit string, info *debug.BuildInfo) (string, string) {
	if version == "dev" && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = info.Main.Version
	}
	if commit == "none" {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				commit = s.Value
				if len(commit) > 12 {
					commit = commit[:12]
				}
			}
		}
	}
	return version, commit
}
