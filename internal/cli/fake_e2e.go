//go:build e2etest

package cli

import (
	"os"

	"github.com/dshills/faultline/internal/llm"
	"github.com/dshills/faultline/internal/llm/fake"
)

// In e2etest builds, provider "fake" replays the recorded responses in the
// directory named by FAULTLINE_FAKE_RESPONSES (PLAN.md Phase 13).
func init() {
	newFakeProvider = func() (llm.Provider, error) {
		return fake.New(os.Getenv("FAULTLINE_FAKE_RESPONSES"))
	}
}
