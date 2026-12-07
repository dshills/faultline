package extract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
)

// CacheKey is sha256(spec bytes, plan bytes, provider, model, prompt
// version) (§14.5). The document names also enter the key, because the
// prompt and the IR's refs carry them, and so does whether a plan was given
// at all (an absent plan is not an empty one). Components are
// length-prefixed so they cannot run together.
func CacheKey(spec Doc, plan *Doc, provider, model string) string {
	planName, planData, hasPlan := "", []byte(nil), "0"
	if plan != nil {
		planName, planData, hasPlan = plan.Name, plan.Data, "1"
	}
	h := sha256.New()
	for _, p := range [][]byte{spec.Data, planData, []byte(provider), []byte(model), []byte(PromptVersion),
		[]byte(spec.Name), []byte(hasPlan), []byte(planName)} {
		_, _ = fmt.Fprintf(h, "%d:", len(p))
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// cacheEntry is the stored form: the accepted IR JSON. Only responses that
// validated are cached, so a cache hit never needs repair.
type cacheEntry struct {
	PromptVersion string          `json:"prompt_version"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	IR            json.RawMessage `json:"ir"`
}

func cachePath(dir, key string) string { return filepath.Join(dir, key+".json") }

// cacheGet returns the cached IR JSON for key, or nil if absent. A corrupt
// entry is treated as absent.
func cacheGet(dir, key string) []byte {
	b, err := os.ReadFile(cachePath(dir, key))
	if errors.Is(err, fs.ErrNotExist) || err != nil {
		return nil
	}
	var e cacheEntry
	if json.Unmarshal(b, &e) != nil || e.PromptVersion != PromptVersion || len(e.IR) == 0 {
		return nil
	}
	return e.IR
}

func cachePut(dir, key, provider, model string, irJSON []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("create %s: %w", dir, err))
	}
	b, err := json.MarshalIndent(cacheEntry{PromptVersion: PromptVersion, Provider: provider, Model: model, IR: irJSON}, "", "  ")
	if err != nil {
		return exitcode.Wrap(exitcode.Internal, err)
	}
	return fsutil.WriteFileAtomic(cachePath(dir, key), append(b, '\n'), 0o644)
}
