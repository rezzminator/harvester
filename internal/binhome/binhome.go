// Package binhome owns the launcher's binary home, where
// plugins/harvester/libexec/harvester installs each plugin version's binary as
// {HARVESTER_HOME:-$HOME/.local/share/harvester}/bin/{version}/harvester and
// points the stable link bin/harvester at the version it last started.
//
// Entry points:
//   - Root, StableLink: where the launcher installs and what it links.
//   - Stamp: marks the running binary's version directory as used now.
//   - Prune: removes the version directories nothing uses any more.
//
// Files:
//   - prune.go: Stamp, Prune and the report it returns.
package binhome

import (
	"os"
	"path/filepath"
)

// Root is where the launcher installs release binaries and takes its
// .install.lock: {HARVESTER_HOME:-$HOME/.local/share/harvester}.
func Root(home string) string {
	if root := os.Getenv("HARVESTER_HOME"); root != "" {
		return root
	}
	return filepath.Join(home, ".local", "share", "harvester")
}

// StableLink is the stable link the launcher publishes, Root/bin/harvester.
func StableLink(home string) string { return filepath.Join(binDir(home), "harvester") }

func binDir(home string) string { return filepath.Join(Root(home), "bin") }
