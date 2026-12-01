// Package gather exposes only process liveness needed by environment pruning.
package gather

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type ProcFS interface{ PIDs() ([]int, error) }
type ProcExecutable interface{ Executable(int) (string, error) }
type ProcessIdentity struct {
	EffectiveUID uint32
	Command      string
	Zombie       bool
}
type ProcIdentity interface {
	ProcessIdentity(int) (ProcessIdentity, error)
}
type RealProcFS struct{ Root string }

func NewProcFS(root string) ProcFS {
	if root != "" {
		if info, err := os.Stat(root); err == nil && info.IsDir() {
			if filepath.Clean(root) == "/proc" {
				return nativeProcFS()
			}
			return RealProcFS{Root: root}
		}
	}
	return nativeProcFS()
}

func (proc RealProcFS) root() string {
	if proc.Root == "" {
		return "/proc"
	}
	return proc.Root
}

func (proc RealProcFS) PIDs() ([]int, error) {
	entries, err := os.ReadDir(proc.root())
	if err != nil {
		return nil, fmt.Errorf("read proc root: %w", err)
	}
	pids := make([]int, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids, nil
}

func (proc RealProcFS) Executable(pid int) (string, error) {
	path, err := os.Readlink(proc.path(pid, "exe"))
	if err != nil {
		return "", fmt.Errorf("read process %d executable: %w", pid, err)
	}
	return strings.TrimSuffix(path, " (deleted)"), nil
}

func (proc RealProcFS) path(pid int, element string) string {
	return filepath.Join(proc.root(), strconv.Itoa(pid), element)
}
