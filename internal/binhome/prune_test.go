package binhome

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/clock"
	"github.com/rezzminator/harvester/internal/testjail"
)

func TestMain(m *testing.M) { os.Exit(testjail.Run(m)) }

var pruneNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// addVersion makes bin/{name}/harvester of size bytes, its directory last used age ago.
func addVersion(t *testing.T, bin, name string, size int, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(bin, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if size > 0 {
		if err := os.WriteFile(filepath.Join(dir, "harvester"), make([]byte, size), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stamp := pruneNow.Add(-age)
	if err := os.Chtimes(dir, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPruneVersionDirectories(t *testing.T) {
	day := 24 * time.Hour
	old := 30 * day
	tests := []struct {
		name    string
		age     time.Duration
		live    bool
		noProc  bool
		failRm  bool
		own     bool
		ownLink bool
		link    bool
		file    bool
		lock    bool
		size    int
		removed bool
		kept    string
		failed  bool
	}{
		{name: "own", age: old, own: true, size: 5, kept: "the running binary's"},
		{name: "ownthroughlink", age: old, own: true, ownLink: true, size: 5, kept: "the running binary's"},
		{name: "link", age: old, link: true, size: 5, kept: "the stable link's target"},
		{name: "live", age: old, live: true, size: 5, kept: "pid 4242 runs from it"},
		{name: "fresh", age: day, size: 5, kept: "used within 168h0m0s"},
		{name: "old", age: old, size: 1234, removed: true},
		{name: "empty", age: old, removed: true},
		{name: "atwindow", age: supersededAfter, size: 5, kept: "used within 168h0m0s"},
		{name: "justafter", age: supersededAfter + time.Nanosecond, size: 7, removed: true},
		{name: "justbefore", age: supersededAfter - time.Nanosecond, size: 5, kept: "used within 168h0m0s"},
		{name: "noprocs", age: old, noProc: true, size: 5, kept: "liveness unreadable: read processes: open {proc}: no such file or directory"},
		{name: "installing", age: old, lock: true, size: 5, kept: "an install holds {lock}"},
		{name: "linkisfile", age: old, file: true, size: 9, removed: true},
		{name: "rmfails", age: old, failRm: true, size: 5, failed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HARVESTER_HOME", "")
			bin := filepath.Join(Root(home), "bin")
			dir := addVersion(t, bin, "1.0.0", tt.size, tt.age)
			other := addVersion(t, bin, "2.0.0", 3, 0)
			if err := os.Symlink("2.0.0/harvester", filepath.Join(bin, "harvester")); err != nil {
				t.Fatal(err)
			}
			if tt.link {
				os.Remove(filepath.Join(bin, "harvester"))
				if err := os.Symlink("1.0.0/harvester", filepath.Join(bin, "harvester")); err != nil {
					t.Fatal(err)
				}
			}
			if tt.file {
				os.Remove(filepath.Join(bin, "harvester"))
				if err := os.WriteFile(filepath.Join(bin, "harvester"), []byte("copied binary"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			lock := filepath.Join(Root(home), ".install.lock")
			if tt.lock {
				if err := os.Mkdir(lock, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			executable := filepath.Join(other, "harvester")
			if tt.own {
				executable = filepath.Join(dir, "harvester")
			}
			if tt.ownLink {
				// macOS's os.Executable keeps a symlink it was started through, as the stable link is.
				executable = filepath.Join(t.TempDir(), "harvester")
				if err := os.Symlink(filepath.Join(dir, "harvester"), executable); err != nil {
					t.Fatal(err)
				}
			}
			proc := filepath.Join(t.TempDir(), "proc")
			if !tt.noProc {
				if err := os.MkdirAll(filepath.Join(proc, "4242"), 0o700); err != nil {
					t.Fatal(err)
				}
				exe := "/usr/bin/other"
				if tt.live {
					exe = filepath.Join(dir, "harvester")
				}
				if err := os.Symlink(exe, filepath.Join(proc, "4242", "exe")); err != nil {
					t.Fatal(err)
				}
			}
			restoreOS, restoreRm := hostGOOS, removeAll
			hostGOOS = "linux"
			if tt.failRm {
				removeAll = func(string) error { return errors.New("device busy") }
			}
			t.Cleanup(func() { hostGOOS, removeAll = restoreOS, restoreRm })
			report := Prune(Options{Clock: clock.NewFake(pruneNow), Home: home, Executable: executable, ProcRoot: proc})
			// other holds the stable link and, unless the case runs from dir, the running binary.
			wantKept := []Kept{{Path: other, Reason: "the running binary's"}}
			if tt.own {
				wantKept = []Kept{{Path: other, Reason: "the stable link's target"}}
			}
			if tt.kept != "" {
				reason := tt.kept
				if tt.noProc {
					reason = "liveness unreadable: read processes: open " + proc + ": no such file or directory"
				}
				if tt.lock {
					reason = "an install holds " + lock
				}
				wantKept = append(wantKept, Kept{Path: dir, Reason: reason})
			}
			slices.SortFunc(report.Kept, func(a, b Kept) int { return compareStrings(a.Path, b.Path) })
			slices.SortFunc(wantKept, func(a, b Kept) int { return compareStrings(a.Path, b.Path) })
			if !slices.Equal(report.Kept, wantKept) {
				t.Fatalf("kept = %+v, want %+v", report.Kept, wantKept)
			}
			var wantRemoved []Pruned
			if tt.removed {
				wantRemoved = []Pruned{{Path: dir, Bytes: int64(tt.size)}}
			}
			if !slices.Equal(report.Removed, wantRemoved) {
				t.Fatalf("removed = %+v, want %+v", report.Removed, wantRemoved)
			}
			if tt.failed {
				if len(report.Failed) != 1 || report.Failed[0].Path != dir || report.Failed[0].Err.Error() != "device busy" {
					t.Fatalf("failed = %+v, want %s: device busy", report.Failed, dir)
				}
			} else if len(report.Failed) != 0 {
				t.Fatalf("failed = %+v, want none", report.Failed)
			}
			_, statErr := os.Stat(dir)
			if gone := errors.Is(statErr, os.ErrNotExist); gone != tt.removed {
				t.Fatalf("directory gone = %v, want %v", gone, tt.removed)
			}
		})
	}
}

func compareStrings(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func TestPruneStagingLinksAndAbsentHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HARVESTER_HOME", "")
	if report := Prune(Options{Clock: clock.NewFake(pruneNow), Home: home}); len(report.Removed)+len(report.Kept)+len(report.Failed) != 0 {
		t.Fatalf("absent home report = %+v", report)
	}
	if _, err := os.Lstat(Root(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prune created the binary home: %v", err)
	}
	bin := filepath.Join(Root(home), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, ".harvester-link-11")
	if err := os.Symlink("9.9.9/harvester", link); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	// The link's own mtime cannot be set; the clock moves instead: the window's edge keeps it, one step past removes it.
	edge := Prune(Options{Clock: clock.NewFake(info.ModTime().Add(supersededAfter)), Home: home, ProcRoot: t.TempDir()})
	if len(edge.Removed) != 0 {
		t.Fatalf("link at the window removed: %+v", edge)
	}
	past := Prune(Options{Clock: clock.NewFake(info.ModTime().Add(supersededAfter + time.Nanosecond)), Home: home, ProcRoot: t.TempDir()})
	if want := []Pruned{{Path: link}}; !slices.Equal(past.Removed, want) {
		t.Fatalf("removed = %+v, want %+v", past.Removed, want)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging link remains: %v", err)
	}
}

func TestStampMarksOwnVersionUsedNow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HARVESTER_HOME", "")
	bin := filepath.Join(Root(home), "bin")
	own := addVersion(t, bin, "1.0.0", 5, 30*24*time.Hour)
	other := addVersion(t, bin, "2.0.0", 5, 30*24*time.Hour)
	options := Options{Clock: clock.NewFake(pruneNow), Home: home, Executable: filepath.Join(own, "harvester")}
	if err := Stamp(options); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]time.Time{own: pruneNow, other: pruneNow.Add(-30 * 24 * time.Hour)} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(want) {
			t.Fatalf("%s mtime = %s, want %s", dir, info.ModTime(), want)
		}
	}
	// A binary outside bin/ stamps nothing and is no error.
	if err := Stamp(Options{Clock: clock.NewFake(pruneNow), Home: home, Executable: "/tmp/dev/harvester"}); err != nil {
		t.Fatal(err)
	}
}
