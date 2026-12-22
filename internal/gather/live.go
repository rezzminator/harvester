package gather

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// LiveExecutables maps each readable process to its executable. A process
// gone mid-read, a kernel thread and another user's process are skipped:
// envs and version directories are 0700, so another user cannot run from one.
func LiveExecutables(procRoot, goos string) (map[string]string, error) {
	if goos == "darwin" {
		return darwinLiveExecutables(procRoot)
	}
	if goos != "linux" {
		return nil, fmt.Errorf("%s has no /proc to show a process's executable", goos)
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("read processes: %w", err)
	}
	executables := map[string]string{}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		exe, err := os.Readlink(filepath.Join(procRoot, entry.Name(), "exe"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) ||
			errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EPERM) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read process %s executable: %w", entry.Name(), err)
		}
		executables[entry.Name()] = strings.TrimSuffix(exe, " (deleted)")
	}
	return executables, nil
}

// RunningFrom names a process whose executable lies under dir, or "".
func RunningFrom(executables map[string]string, dir string) string {
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		physical = dir
	}
	for pid, exe := range executables {
		for _, root := range []string{dir, physical} {
			if exe == root || strings.HasPrefix(exe, root+string(filepath.Separator)) {
				return pid
			}
		}
	}
	return ""
}

func darwinLiveExecutables(procRoot string) (map[string]string, error) {
	table := NewProcFS(procRoot)
	images, ok := table.(ProcExecutable)
	if !ok {
		return nil, fmt.Errorf("process table does not expose executable paths")
	}
	pids, err := table.PIDs()
	if err != nil {
		return nil, fmt.Errorf("list executable processes: %w", err)
	}
	result := map[string]string{}
	for _, pid := range pids {
		if identities, ok := table.(ProcIdentity); ok {
			identity, err := identities.ProcessIdentity(pid)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("identify executable process %d: %w", pid, err)
			}
			if identity.Zombie || identity.EffectiveUID != uint32(os.Geteuid()) {
				continue
			}
		}
		path, err := images.Executable(pid)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect live executable %d: %w", pid, err)
		}
		result[strconv.Itoa(pid)] = path
	}
	return result, nil
}
