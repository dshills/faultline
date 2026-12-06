// Package project resolves the on-disk layout of a Faultline project
// (SPEC.md §4).
package project

import (
	"path/filepath"
)

// Layout holds absolute paths for one project.
type Layout struct {
	Root string
}

// New returns the layout rooted at dir (made absolute).
func New(dir string) (Layout, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Layout{}, err
	}
	return Layout{Root: abs}, nil
}

// Dir is the .faultline directory.
func (l Layout) Dir() string { return filepath.Join(l.Root, ".faultline") }

// Config is .faultline/config.yaml.
func (l Layout) Config() string { return filepath.Join(l.Dir(), "config.yaml") }

// GitIgnore is .faultline/.gitignore.
func (l Layout) GitIgnore() string { return filepath.Join(l.Dir(), ".gitignore") }

// Twin is .faultline/twin.yaml.
func (l Layout) Twin() string { return filepath.Join(l.Dir(), "twin.yaml") }

// TwinBak is .faultline/twin.yaml.bak.
func (l Layout) TwinBak() string { return filepath.Join(l.Dir(), "twin.yaml.bak") }

// TwinRejected is .faultline/twin.rejected.yaml.
func (l Layout) TwinRejected() string { return filepath.Join(l.Dir(), "twin.rejected.yaml") }

// Coverage is .faultline/coverage.json.
func (l Layout) Coverage() string { return filepath.Join(l.Dir(), "coverage.json") }

// Lock is .faultline/faultline.lock.
func (l Layout) Lock() string { return filepath.Join(l.Dir(), "faultline.lock") }

// Corpus is .faultline/corpus.
func (l Layout) Corpus() string { return filepath.Join(l.Dir(), "corpus") }

// Build is .faultline/build.
func (l Layout) Build() string { return filepath.Join(l.Dir(), "build") }

// Cache is .faultline/cache.
func (l Layout) Cache() string { return filepath.Join(l.Dir(), "cache") }

// LastRun is .faultline/cache/last-run.json.
func (l Layout) LastRun() string { return filepath.Join(l.Cache(), "last-run.json") }

// Abs resolves a project-relative path.
func (l Layout) Abs(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(l.Root, p)
}
