// Package gitpath answers one question: does a path sit inside a git work tree? Data that describes your own
// infrastructure (the map database) must never land where a commit could pick it up, so it is refused there.
package gitpath

import (
	"os"
	"path/filepath"
)

// InsideWorkTree reports whether path, or the directory it would be created in, lies inside a git work tree: some
// directory from it up to the root holds a .git entry (a directory, or the file a worktree or submodule has).
func InsideWorkTree(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	dir := abs
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		dir = filepath.Dir(abs)
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}
