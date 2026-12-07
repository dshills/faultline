package version

import (
	"runtime/debug"
	"testing"
)

func TestResolve(t *testing.T) {
	installed := &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}
	checkout := &debug.BuildInfo{
		Main:     debug.Module{Version: "(devel)"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "63731bb1234567890abcdef"}},
	}
	tests := []struct {
		name                 string
		version, commit      string
		info                 *debug.BuildInfo
		wantVersion, wantCmt string
	}{
		{"go install @version", "dev", "none", installed, "v0.1.0", "none"},
		{"checkout build", "dev", "none", checkout, "dev", "63731bb12345"},
		{"ldflags win", "v9.9.9", "abc", installed, "v9.9.9", "abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, c := resolve(tt.version, tt.commit, tt.info)
			if v != tt.wantVersion || c != tt.wantCmt {
				t.Errorf("resolve = %q, %q; want %q, %q", v, c, tt.wantVersion, tt.wantCmt)
			}
		})
	}
}
