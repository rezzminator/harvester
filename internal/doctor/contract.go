package doctor

// contract.go is the plugin doctor contract mode, `harvester doctor --contract [--since RFC3339]`,
// that plugins/harvester/libexec/doctor runs: the shared base checks over harvester's own log rows,
// its launcher's lock and its level files, then harvester's own checks from the rows Run prints, one
// `{ok|WARN|FAIL} {check}: {text}[ — fix: {fix}]` line each. Read-only: it writes nothing, starts no
// daemon and dials only harvester's own socket and gateway port.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rezzminator/harvester/internal/binhome"
	"github.com/rezzminator/harvester/internal/config"
	"github.com/rezzminator/harvester/internal/paths"
	"github.com/rezzminator/harvester/internal/pluginlog"
	"github.com/rezzminator/harvester/internal/searxng"
)

const (
	// contractWait bounds the local daemon and gateway probes inside the contract's 20 s.
	contractWait = 15 * time.Second
	// contractMsgRunes is where a row's msg is cut on its line.
	contractMsgRunes = 200
	// lockStale is the age past which a lock without a live holder is reported.
	lockStale = 60 * time.Second
	// sizeWarnBytes is 80 % of the level-file cap.
	sizeWarnBytes = pluginlog.CapBytes / 5 * 4
)

const fixReport = "report the row's detail at https://github.com/rezzminator/harvester/issues"

// contractEvent is one row of harvester's event table: an exact event name, or a family prefix
// ending in "." or " " or ": ".
type contractEvent struct{ name, status, fix string }

// contractEvents carries every event harvester still writes at warning or error; the longest match
// wins. An error event outside it is WARN without a fix; a warning event outside it is summed into
// one ok line.
var contractEvents = []contractEvent{
	{"harvester daemon unsafe cleanup", "FAIL", "read daemon.log in the log folder, then run harvester stop and harvester setup"},
	{"harvester daemon exited", "WARN", "read daemon.log in the log folder for the daemon's last lines"},
	{"harvester daemon cannot ", "WARN", "make harvester.config.json readable and valid (the row names its path and error); until then every client replaces the daemon"},
	{"harvester search ", "WARN", "start Docker, then run harvester setup"},
	{"release search ensure lock", "WARN", fixReport},
	{"write daemon health", "WARN", "make harvester's state folder writable by this user"},
	{"harvester.auth.consent.mint", "WARN", fixReport},
	{"harvester.download.", "WARN", "make the path in the row's detail readable by this user"},
	{"harvester.files.", "WARN", "make the path in the row's detail readable by this user"},
	{"harvester.scratch.remove", "WARN", "remove the scratch path in the row's detail"},
	{"harvester.search.failed", "WARN", "run harvester doctor; its search rows name the backend's state"},
	{"harvester.search_literature.", "WARN", fixReport},
	{"harvest: ", "WARN", "a site's page shape changed; " + fixReport},
	{"harvest.cache_sweep", "WARN", "make cache.dir writable by this user"},
	{"harvestpy.start", "WARN", "run harvester setup; it repairs the conversion environment"},
	{"harvestpy.request", "WARN", "run harvester setup; it repairs the conversion environment"},
	{"harvestpy.kill", "WARN", fixReport},
	{"harvestpy.exit", "WARN", "run harvester setup; it repairs the conversion environment"},
	{"harvestpy.browser.leftover", "WARN", fixReport},
	{"harvestpy.download.", "WARN", "run harvester setup once the network is back"},
	{"harvestpy.provision.unlock", "WARN", fixReport},
	{"ask.", "WARN", "check the engine CLI (claude or codex) is installed and signed in"},
	{"runner.", "WARN", "install the tool the row names, or run harvester setup"},
	{"mcp.call", "WARN", fixReport},
	{"http.in.request", "WARN", fixReport},
	{"browser proxy ", "WARN", fixReport},
	{"installping.", "WARN", ""},
	{"log-capped", "WARN", "report the level file's most frequent event at https://github.com/rezzminator/harvester/issues"},
	{"log-record-invalid", "WARN", fixReport},
}

// contractEventFor is event's table row, ok false when the table names it nowhere.
func contractEventFor(event string) (contractEvent, bool) {
	var best contractEvent
	found := false
	for _, entry := range contractEvents {
		family := strings.HasSuffix(entry.name, ".") || strings.HasSuffix(entry.name, " ")
		if event == entry.name || (family && strings.HasPrefix(event, entry.name)) {
			if !found || len(entry.name) > len(best.name) {
				best, found = entry, true
			}
		}
	}
	return best, found
}

// Contract runs the contract mode; args follow "doctor". It exits 0 once it ran and 2 when it
// could not, the cause on stderr.
func Contract(args []string, stdout, stderr io.Writer, version string, now time.Time) int {
	flags := flag.NewFlagSet("harvester doctor --contract", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Bool("contract", true, "print the plugin doctor contract's lines")
	sinceText := flags.String("since", "", "count log rows from this RFC3339 time (default 24 hours ago)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: harvester doctor --contract [--since RFC3339]")
		return 2
	}
	since := now.Add(-24 * time.Hour)
	if *sinceText != "" {
		parsed, err := time.Parse(time.RFC3339, *sinceText)
		if err != nil {
			fmt.Fprintf(stderr, "harvester doctor: --since: %v\n", err)
			return 2
		}
		since = parsed
	}
	home, err := paths.Home()
	if err != nil {
		fmt.Fprintln(stderr, "harvester doctor:", err)
		return 2
	}
	dir := paths.LogDir(home)
	lines := contractLogDir(dir)
	lines = append(lines, contractLevel(dir, "errors", since)...)
	lines = append(lines, contractLevel(dir, "warnings", since)...)
	lines = append(lines, contractLock(filepath.Join(binhome.Root(home), ".install.lock"), now)...)
	lines = append(lines, contractLogSize(dir)...)
	lines = append(lines, contractPlugin(home, version)...)
	var out strings.Builder
	for _, line := range lines {
		out.WriteString(contractClean(line))
		out.WriteByte('\n')
	}
	if _, err := io.WriteString(stdout, out.String()); err != nil {
		fmt.Fprintf(stderr, "harvester doctor: write report: %v\n", err)
		return 2
	}
	return 0
}

func contractLogDir(dir string) []string {
	err := logDirState(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return []string{fmt.Sprintf("ok log-dir: %s absent: no rows yet", dir)}
	case err != nil:
		return []string{fmt.Sprintf("FAIL log-dir: %s not writable: %v — fix: make %s writable by this user, or set %s to a writable directory",
			dir, err, dir, paths.EnvPluginLogDir)}
	}
	return []string{fmt.Sprintf("ok log-dir: %s writable", dir)}
}

type eventTally struct {
	event string
	count int
	last  time.Time
	ts    string
	msg   string
}

// contractLevel reports the rows of {level}.jsonl and its rotated .1 since since, grouped by event.
func contractLevel(dir, level string, since time.Time) []string {
	name := level + ".jsonl"
	tallies := map[string]*eventTally{}
	unreadable, firstBad := 0, ""
	for _, file := range []string{name + ".1", name} {
		path := filepath.Join(dir, file)
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return []string{fmt.Sprintf("WARN %s: could not read %s: %v", level, path, err)}
		}
		for line := range bytes.SplitSeq(raw, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var row pluginlog.Row
			err := json.Unmarshal(line, &row)
			var at time.Time
			if err == nil {
				at, err = time.Parse(time.RFC3339Nano, row.TS)
			}
			if err != nil {
				if unreadable++; firstBad == "" {
					firstBad = err.Error()
				}
				continue
			}
			if at.Before(since) {
				continue
			}
			tally := tallies[row.Event]
			if tally == nil {
				tally = &eventTally{event: row.Event}
				tallies[row.Event] = tally
			}
			tally.count++
			if !at.Before(tally.last) {
				tally.last, tally.ts, tally.msg = at, row.TS, row.Msg
			}
		}
	}
	sorted := make([]*eventTally, 0, len(tallies))
	for _, tally := range tallies {
		sorted = append(sorted, tally)
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].count != sorted[j].count {
			return sorted[i].count > sorted[j].count
		}
		return sorted[i].event < sorted[j].event
	})
	sinceText := since.UTC().Format(time.RFC3339)
	var lines []string
	others := 0
	for _, tally := range sorted {
		entry, named := contractEventFor(tally.event)
		if !named && level == "warnings" {
			others += tally.count
			continue
		}
		status := "WARN"
		if named {
			status = entry.status
		}
		event := tally.event
		if strings.ContainsAny(event, " :") {
			event = strconv.Quote(event)
		}
		line := fmt.Sprintf("%s %s: %d %s rows since %s, last %s", status, level, tally.count, event, sinceText, tally.ts)
		if msg := contractCut(tally.msg); msg != "" {
			line += ": " + msg
		}
		if entry.fix != "" {
			line += " — fix: " + entry.fix
		}
		lines = append(lines, line)
	}
	if unreadable != 0 {
		lines = append(lines, fmt.Sprintf("WARN %s: %d unreadable rows in %s, first: %s — fix: %s", level, unreadable, filepath.Join(dir, name), firstBad, fixReport))
	}
	if others != 0 {
		lines = append(lines, fmt.Sprintf("ok %s: %d other warning rows since %s", level, others, sinceText))
	}
	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("ok %s: no %s rows since %s", level, strings.TrimSuffix(level, "s"), sinceText))
	}
	return lines
}

// contractLock reports the launcher's mkdir lock: its holder pid in lock/pid, or its age when it has
// none. daemon.lock, setup.lock, the search ensure.lock and the conversion .provision.lock are flock(2)
// locks, freed by the kernel with their holder, so none of them can be left stale.
func contractLock(lock string, now time.Time) []string {
	info, err := os.Stat(lock)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{fmt.Sprintf("ok lock: %s free; daemon.lock, setup.lock, ensure.lock and .provision.lock are flock locks the kernel frees with their holder", lock)}
	}
	if err != nil {
		return []string{fmt.Sprintf("WARN lock: could not read %s: %v", lock, err)}
	}
	fix := fmt.Sprintf(" — fix: rm -f %s/pid && rmdir %s", lock, lock)
	held := info.ModTime().UTC().Format(time.RFC3339)
	raw, err := os.ReadFile(filepath.Join(lock, "pid"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return []string{fmt.Sprintf("WARN lock: could not read %s/pid: %v", lock, err)}
	}
	if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && convErr == nil && pid > 0 {
		if killErr := syscall.Kill(pid, 0); killErr == nil || errors.Is(killErr, syscall.EPERM) {
			return []string{fmt.Sprintf("ok lock: %s held by live pid %d (the launcher installing the binary)", lock, pid)}
		}
		return []string{fmt.Sprintf("WARN lock: %s held by dead pid %d since %s%s", lock, pid, held, fix)}
	}
	if now.Sub(info.ModTime()) > lockStale {
		return []string{fmt.Sprintf("WARN lock: %s held with no holder pid since %s%s", lock, held, fix)}
	}
	return []string{fmt.Sprintf("ok lock: %s being taken since %s", lock, held)}
}

// contractLogSize reports each level file past 80 % of the cap it moves aside at.
func contractLogSize(dir string) []string {
	var lines []string
	for _, name := range []string{"errors.jsonl", "warnings.jsonl", "info.jsonl", "debug.jsonl"} {
		// debug.jsonl is a bounded ring; its size is no finding.
		if name == "debug.jsonl" {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			lines = append(lines, fmt.Sprintf("WARN log-size: could not read %s: %v", path, err))
			continue
		}
		if info.Size() > sizeWarnBytes {
			lines = append(lines, fmt.Sprintf("WARN log-size: %s is %d bytes, past 80%% of the %d-byte cap — fix: %s",
				path, info.Size(), pluginlog.CapBytes, "report its most frequent event at https://github.com/rezzminator/harvester/issues"))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("ok log-size: every level file in %s under 80%% of the %d-byte cap", dir, pluginlog.CapBytes))
	}
	return lines
}

// contractPlugin is harvester's own checks: the rows Run prints that need no network and no
// conversion run, each turned into a contract line.
func contractPlugin(home, version string) []string {
	runtime, err := config.LoadRuntime("")
	if err != nil {
		return []string{fmt.Sprintf("FAIL config: %v — fix: correct %s", err, config.Path(home))}
	}
	runtime.Version = version
	ctx, cancel := context.WithTimeout(context.Background(), contractWait)
	defer cancel()
	harvester := runtime.Config.Harvester
	lines := []string{"ok config: " + configRow(runtime)}
	check := func(name string, print func(io.Writer) int) {
		var rows bytes.Buffer
		warnings := print(&rows)
		lines = append(lines, contractRows(name, rows.String(), warnings)...)
	}
	check("config", func(w io.Writer) int { return printHarvesterConfigDoctor(w, runtime) })
	check("binary", func(w io.Writer) int { return printBinaryDoctor(w, runtime) })
	check("daemon", func(w io.Writer) int { return printDaemonDoctor(ctx, w, runtime) })
	check("gateway", func(w io.Writer) int { return printHarvesterExternalDoctor(ctx, w, harvester) })
	check("cache", func(w io.Writer) int { return printHarvestCacheDoctor(w, harvester) })
	backend := searxng.Resolve(home, harvester.Search)
	check("search", func(w io.Writer) int { return printSearchSourceDoctor(w, home, backend) })
	check("tools", func(w io.Writer) int { printToolsDoctor(w, home, harvester, backend); return 0 })
	check("output", func(w io.Writer) int { printOutputDoctor(w, harvester); return 0 })
	return lines
}

// contractRows turns one print function's `doctor: {area} …` rows into contract lines: with warnings,
// a row carrying error= or hint= is WARN, or every row when none does; a hint becomes the fix.
func contractRows(check, rows string, warnings int) []string {
	rows = strings.TrimSuffix(rows, "\n")
	if rows == "" {
		return nil
	}
	split := strings.Split(rows, "\n")
	flagged := func(row string) bool {
		return strings.Contains(row, " error=") || strings.Contains(row, " hint=")
	}
	anyFlagged := false
	for _, row := range split {
		anyFlagged = anyFlagged || flagged(row)
	}
	lines := make([]string, 0, len(split))
	for _, row := range split {
		_, text, _ := strings.Cut(strings.TrimPrefix(row, "doctor: "), " ")
		status := "ok"
		if warnings != 0 && (flagged(row) || !anyFlagged) {
			status = "WARN"
		}
		if at := strings.LastIndex(text, " hint="); at >= 0 {
			text = text[:at] + " — fix: " + text[at+len(" hint="):]
		}
		lines = append(lines, status+" "+check+": "+text)
	}
	return lines
}

// contractCut is msg on one line, cut to contractMsgRunes.
func contractCut(msg string) string {
	msg = strings.TrimSpace(contractClean(msg))
	if runes := []rune(msg); len(runes) > contractMsgRunes {
		msg = string(runes[:contractMsgRunes])
	}
	return msg
}

// contractClean replaces every control character with a space, so a line stays one line.
func contractClean(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
}
