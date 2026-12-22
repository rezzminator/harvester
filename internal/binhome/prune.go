package binhome

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/rezzminator/harvester/internal/clock"
	"github.com/rezzminator/harvester/internal/gather"
)

// supersededAfter is how long a version directory goes unused before it is
// garbage: two engines can hold different plugin versions at once, and each
// start stamps its own, so a version in use is never this old.
const supersededAfter = 7 * 24 * time.Hour

// stagingPrefix names the launcher's stable-link staging links.
const stagingPrefix = ".harvester-link-"

// removeAll removes one superseded version directory; a test swaps it to fail.
var removeAll = os.RemoveAll

// hostGOOS is the OS whose process table the prune reads; a test pins it.
var hostGOOS = runtime.GOOS

// Pruned is one removed version directory or staging link.
type Pruned struct {
	Path  string
	Bytes int64
}

// Kept is one version directory a prune kept, and why.
type Kept struct{ Path, Reason string }

// Failure is one failed look or removal.
type Failure struct {
	Path string
	Err  error
}

// Report is one prune pass over the binary home.
type Report struct {
	Removed []Pruned
	Kept    []Kept
	Failed  []Failure
}

// Options is what a prune reads: the clock, the user home Root derives from,
// the running binary, and the process table (empty ProcRoot: the host's).
type Options struct {
	Clock      clock.Clock
	Home       string
	Executable string
	ProcRoot   string
}

// ownVersion is the name of the running binary's version directory under bin/, or "".
// A binary started through the stable link or another symlink resolves to the
// version directory it runs from: macOS's os.Executable keeps the exec'd path.
func ownVersion(home, executable string) string {
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	dir := filepath.Dir(executable)
	bin := binDir(home)
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	if filepath.Dir(dir) != bin {
		return ""
	}
	return filepath.Base(dir)
}

// Stamp sets the modification time of the running binary's version directory
// to now, the "last used" a prune reads. A binary outside bin/ is left alone.
func Stamp(options Options) error {
	version := ownVersion(options.Home, options.Executable)
	if version == "" {
		return nil
	}
	dir := filepath.Join(binDir(options.Home), version)
	now := options.Clock.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		return fmt.Errorf("stamp %s: %w", dir, err)
	}
	return nil
}

// Prune removes every version directory that is not the running binary's, not
// the stable link's target, run from by no live process and unused for longer
// than supersededAfter, plus a staging link as old. Failures are reported, never
// fatal; an unreadable process table or a held launcher install lock keeps every
// candidate; a host with no binary home is left without one.
func Prune(options Options) Report {
	var report Report
	bin := binDir(options.Home)
	entries, err := os.ReadDir(bin)
	if errors.Is(err, fs.ErrNotExist) {
		return report
	}
	if err != nil {
		report.Failed = append(report.Failed, Failure{Path: bin, Err: err})
		return report
	}
	own := ownVersion(options.Home, options.Executable)
	linked := ""
	target, err := os.Readlink(StableLink(options.Home))
	switch {
	case err == nil:
		linked = filepath.Base(filepath.Dir(target))
	case errors.Is(err, syscall.EINVAL):
		// bin/harvester is a file, not the launcher's link: it targets no version directory.
	case !errors.Is(err, fs.ErrNotExist):
		report.Failed = append(report.Failed, Failure{Path: StableLink(options.Home), Err: err})
		return report
	}
	// The launcher installs into a version directory under .install.lock and
	// may wait for it in an existing, old, empty one: nothing goes while it is held.
	installing := ""
	lock := filepath.Join(Root(options.Home), ".install.lock")
	if _, err := os.Lstat(lock); err == nil {
		installing = "an install holds " + lock
	} else if !errors.Is(err, fs.ErrNotExist) {
		installing = "install lock unreadable: " + err.Error()
	}
	now := options.Clock.Now()
	executables, liveErr := gather.LiveExecutables(options.ProcRoot, hostGOOS)
	for _, entry := range entries {
		path := filepath.Join(bin, entry.Name())
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			report.Failed = append(report.Failed, Failure{Path: path, Err: err})
			continue
		}
		unused := now.Sub(info.ModTime()) > supersededAfter
		switch {
		case strings.HasPrefix(entry.Name(), stagingPrefix) && entry.Type()&fs.ModeSymlink != 0:
			if unused {
				report.remove(path, 0)
			}
		case !entry.IsDir():
		case entry.Name() == own:
			report.Kept = append(report.Kept, Kept{Path: path, Reason: "the running binary's"})
		case entry.Name() == linked:
			report.Kept = append(report.Kept, Kept{Path: path, Reason: "the stable link's target"})
		case !unused:
			report.Kept = append(report.Kept, Kept{Path: path, Reason: "used within " + supersededAfter.String()})
		case installing != "":
			report.Kept = append(report.Kept, Kept{Path: path, Reason: installing})
		case liveErr != nil:
			report.Kept = append(report.Kept, Kept{Path: path, Reason: "liveness unreadable: " + liveErr.Error()})
		default:
			if pid := gather.RunningFrom(executables, path); pid != "" {
				report.Kept = append(report.Kept, Kept{Path: path, Reason: "pid " + pid + " runs from it"})
				continue
			}
			report.remove(path, treeBytes(path))
		}
	}
	return report
}

func (report *Report) remove(path string, bytes int64) {
	if err := removeAll(path); err != nil {
		report.Failed = append(report.Failed, Failure{Path: path, Err: err})
		return
	}
	report.Removed = append(report.Removed, Pruned{Path: path, Bytes: bytes})
}

// treeBytes sums the regular files under dir; an unreadable one counts 0.
func treeBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
