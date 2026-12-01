package doctor

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/config"
	"github.com/rezzminator/harvester/internal/daemon"
	"github.com/rezzminator/harvester/internal/paths"
)

var contractGrammar = regexp.MustCompile(`^(ok|WARN|FAIL) [a-z0-9][a-z0-9.-]*: .+$`)

const contractFixReport = "report the row's detail at https://github.com/rezzminator/harvester/issues"

// deadPID is the pid of a process that ran and was reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	command := exec.Command("true")
	if err := command.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	return command.Process.Pid
}

// snapshot lists every path under roots with its size and modification time.
func snapshot(t *testing.T, roots ...string) string {
	t.Helper()
	var out strings.Builder
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			out.WriteString(path + " " + strconv.FormatInt(info.Size(), 10) + " " + info.ModTime().String() + "\n")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

func TestContractReportsLogRowsLocksAndOwnChecks(t *testing.T) {
	home := stateHome(t)
	for name, value := range map[string]string{paths.EnvHome: home, "HOME": home, "XDG_CONFIG_HOME": "", "XDG_CACHE_HOME": "", "HARVESTER_CONFIG": ""} {
		t.Setenv(name, value)
	}
	logs := t.TempDir()
	t.Setenv(paths.EnvPluginLogDir, logs)
	install := filepath.Join(home, "install")
	t.Setenv("HARVESTER_HOME", install)
	stubSeam(t, &executable, func() (string, error) { return "/opt/harvester/bin/0.4.0/harvester", nil })
	stubSeam(t, &daemonStatus, func(context.Context, config.Runtime) (daemon.StatusInfo, error) {
		return daemon.StatusInfo{}, daemon.ErrDaemonAbsent
	})
	dir := filepath.Join(logs, "harvester")
	row := func(ts, level, event, msg string) string {
		return `{"ts":"` + ts + `","plugin":"harvester","level":"` + level + `","event":` + strconv.Quote(event) + `,"msg":` + strconv.Quote(msg) + `,"where":"x"}` + "\n"
	}
	long := strings.Repeat("x", 250)
	mustWrite(t, filepath.Join(dir, "errors.jsonl.1"), row("2026-11-30T13:00:00Z", "error", "http.out.request", "context deadline exceeded"))
	mustWrite(t, filepath.Join(dir, "errors.jsonl"),
		row("2026-11-30T11:59:59Z", "error", "http.out.request", "before since")+
			row("2026-12-01T10:00:00.5Z", "error", "http.out.request", "dial tcp: i/o timeout")+
			row("2026-12-01T09:00:00Z", "error", "harvester daemon unsafe cleanup", "line1\nline2")+
			"{not json\n")
	mustWrite(t, filepath.Join(dir, "warnings.jsonl"),
		row("2026-12-01T08:00:00Z", "warning", "harvest: a Substack page's preload does not decode", long)+
			row("2026-12-01T08:00:03Z", "warning", "harvester daemon cannot reload its configuration; it reports itself stale", "read config: unexpected EOF")+
			row("2026-12-01T08:00:01Z", "warning", "harvestpy.stderr", "noise")+
			row("2026-12-01T08:00:02Z", "warning", "harvestpy.stderr", "noise"))
	info := filepath.Join(dir, "info.jsonl")
	mustWrite(t, info, "")
	if err := os.Truncate(info, 16777217); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(install, ".install.lock")
	pid := deadPID(t)
	mustWrite(t, filepath.Join(lock, "pid"), strconv.Itoa(pid)+"\n")
	held := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	if err := os.Chtimes(lock, held, held); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, home, logs)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var stdout, stderr bytes.Buffer
	if code := Contract([]string{"--contract"}, &stdout, &stderr, "0.4.0", now); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, &stderr)
	}
	state := filepath.Join(home, ".local", "state", "harvester")
	since := "rows since 2026-11-30T12:00:00Z"
	want := []string{
		"ok log-dir: " + dir + " writable",
		"WARN errors: 2 http.out.request " + since + ", last 2026-12-01T10:00:00.5Z: dial tcp: i/o timeout",
		`FAIL errors: 1 "harvester daemon unsafe cleanup" ` + since + ", last 2026-12-01T09:00:00Z: line1 line2 — fix: read daemon.log in the log folder, then run harvester stop and harvester setup",
		"WARN errors: 1 unreadable rows in " + dir + "/errors.jsonl, first: invalid character 'n' looking for beginning of object key string — fix: " + contractFixReport,
		`WARN warnings: 1 "harvest: a Substack page's preload does not decode" ` + since + ", last 2026-12-01T08:00:00Z: " + long[:200] + " — fix: a site's page shape changed; " + contractFixReport,
		`WARN warnings: 1 "harvester daemon cannot reload its configuration; it reports itself stale" ` + since +
			", last 2026-12-01T08:00:03Z: read config: unexpected EOF — fix: make harvester.config.json readable and valid " +
			"(the row names its path and error); until then every client replaces the daemon",
		"ok warnings: 2 other warning " + since,
		"WARN lock: " + lock + " held by dead pid " + strconv.Itoa(pid) + " since 2026-12-01T11:00:00Z — fix: rm -f " + lock + "/pid && rmdir " + lock,
		"WARN log-size: " + info + " is 16777217 bytes, past 80% of the 20971520-byte cap — fix: report its most frequent event at https://github.com/rezzminator/harvester/issues",
		"ok config: harvester path=" + filepath.Join(home, ".config", "harvester", "harvester.config.json") + " exists=false",
		"ok binary: version=0.4.0 path=/opt/harvester/bin/0.4.0/harvester link=" + install + "/bin/harvester absent (the plugin's launcher creates it at its first run)",
		"ok daemon: running=false socket=" + state + "/daemon.sock (the first MCP session or harvester setup starts it)",
		"ok cache: dir=" + state + "/cache entries=0 ttl=24h0m0s",
		"WARN search: source=none detail=no managed backend yet record=" + state + "/search/managed.json — fix: for web search, run harvester setup with Docker running, or set search.searxngURL or search.braveApiKey in harvester.config.json",
		"ok tools: new_session=read,download_file,search_literature search_web=not_listed reason=none (no managed backend yet)",
		"ok output: maxResultBytes=50000 maxInlineChars=50000",
	}
	if got := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
		if !contractGrammar.MatchString(line) {
			t.Errorf("line outside the contract grammar: %q", line)
		}
	}
	if after := snapshot(t, home, logs); after != before {
		t.Fatalf("the doctor changed the tree\nbefore\n%s\nafter\n%s", before, after)
	}
	stdout.Reset()
	if code := Contract([]string{"--contract", "--since", "2026-12-01T09:30:00Z"}, &stdout, &stderr, "0.4.0", now); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, &stderr)
	}
	if got, want := strings.Split(stdout.String(), "\n")[1], "WARN errors: 1 http.out.request rows since 2026-12-01T09:30:00Z, last 2026-12-01T10:00:00.5Z: dial tcp: i/o timeout"; got != want {
		t.Fatalf("--since line %q, want %q", got, want)
	}
}

func TestContractUsage(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantStderr string
	}{
		{[]string{"--contract", "--since", "yesterday"}, "harvester doctor: --since: parsing time \"yesterday\" as \"2006-01-02T15:04:05Z07:00\": cannot parse \"yesterday\" as \"2006\"\n"},
		{[]string{"--contract", "extra"}, "usage: harvester doctor --contract [--since RFC3339]\n"},
	} {
		var stdout, stderr bytes.Buffer
		if code := Contract(tc.args, &stdout, &stderr, "0.4.0", time.Now()); code != 2 || stderr.String() != tc.wantStderr || stdout.Len() != 0 {
			t.Errorf("%v: code=%d stderr=%q stdout=%q, want 2 %q", tc.args, code, &stderr, &stdout, tc.wantStderr)
		}
	}
}

func TestContractLogDir(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	mustWrite(t, file, "x")
	for _, tc := range []struct{ dir, want string }{
		{filepath.Join(root, "absent"), "ok log-dir: " + root + "/absent absent: no rows yet"},
		{root, "ok log-dir: " + root + " writable"},
		{file, "FAIL log-dir: " + file + " not writable: not a directory — fix: make " + file + " writable by this user, or set PLUGIN_LOG_DIR to a writable directory"},
	} {
		if got := contractLogDir(tc.dir); len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s: got %q, want %q", tc.dir, got, tc.want)
		}
	}
}

func TestContractLockStaleness(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		pid  string
		age  time.Duration
		want func(lock string) string
	}{
		{"absent", "", 0, func(lock string) string {
			return "ok lock: " + lock + " free; daemon.lock, setup.lock, ensure.lock and .provision.lock are flock locks the kernel frees with their holder"
		}},
		{"live holder", strconv.Itoa(os.Getpid()), time.Hour, func(lock string) string {
			return "ok lock: " + lock + " held by live pid " + strconv.Itoa(os.Getpid()) + " (the launcher installing the binary)"
		}},
		{"no pid at the bound", "-", 60 * time.Second, func(lock string) string {
			return "ok lock: " + lock + " being taken since 2026-12-01T11:59:00Z"
		}},
		{"no pid past the bound", "-", 61 * time.Second, func(lock string) string {
			return "WARN lock: " + lock + " held with no holder pid since 2026-12-01T11:58:59Z — fix: rm -f " + lock + "/pid && rmdir " + lock
		}},
		{"garbled pid past the bound", "abc", 61 * time.Second, func(lock string) string {
			return "WARN lock: " + lock + " held with no holder pid since 2026-12-01T11:58:59Z — fix: rm -f " + lock + "/pid && rmdir " + lock
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := filepath.Join(t.TempDir(), ".install.lock")
			if tc.name != "absent" {
				if err := os.Mkdir(lock, 0o700); err != nil {
					t.Fatal(err)
				}
				if tc.pid != "-" {
					mustWrite(t, filepath.Join(lock, "pid"), tc.pid+"\n")
				}
				at := now.Add(-tc.age)
				if err := os.Chtimes(lock, at, at); err != nil {
					t.Fatal(err)
				}
			}
			if got := contractLock(lock, now); len(got) != 1 || got[0] != tc.want(lock) {
				t.Fatalf("got %q\nwant %q", got, tc.want(lock))
			}
		})
	}
}

func TestContractLogSizeBound(t *testing.T) {
	for _, tc := range []struct {
		size int64
		warn bool
	}{{16777216, false}, {16777217, true}} {
		dir := t.TempDir()
		file := filepath.Join(dir, "warnings.jsonl")
		mustWrite(t, file, "")
		if err := os.Truncate(file, tc.size); err != nil {
			t.Fatal(err)
		}
		want := "ok log-size: every level file in " + dir + " under 80% of the 20971520-byte cap"
		if tc.warn {
			want = "WARN log-size: " + file + " is 16777217 bytes, past 80% of the 20971520-byte cap — fix: report its most frequent event at https://github.com/rezzminator/harvester/issues"
		}
		if got := contractLogSize(dir); len(got) != 1 || got[0] != want {
			t.Errorf("size %d: got %q, want %q", tc.size, got, want)
		}
		// debug.jsonl is a bounded ring: full, it is no finding beside warnings.jsonl's verdict.
		debug := filepath.Join(dir, "debug.jsonl")
		mustWrite(t, debug, "")
		if err := os.Truncate(debug, 20971521); err != nil {
			t.Fatal(err)
		}
		if got := contractLogSize(dir); len(got) != 1 || got[0] != want {
			t.Errorf("size %d with a full debug.jsonl: got %q, want %q", tc.size, got, want)
		}
	}
}
