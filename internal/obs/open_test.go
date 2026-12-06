package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// contractKeys is plugins/CLAUDE.md § Logging's row, in order (session when known).
var contractKeys = []string{"ts", "plugin", "version", "level", "event", "msg", "where", "detail"}

// openJail points the harvester home at a temp tree and returns the two places a log can land: the
// shared PLUGIN_LOG_DIR and the state fallback, with the plugin's older location variable set too.
func openJail(t *testing.T) (shared, state string) {
	t.Helper()
	root := t.TempDir()
	shared, state = filepath.Join(root, "shared"), filepath.Join(root, "state")
	t.Setenv("HARVESTER_HOME_DIR", root)
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("PLUGIN_LOG_DIR", shared)
	t.Setenv("HARVESTER_LOG_LEVEL", "debug")
	t.Setenv("HARVESTER_LOG_MIRROR", "stderr")
	return shared, state
}

func readRows(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		row := map[string]any{}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("row %q: %v", line, err)
		}
		rows = append(rows, row)
	}
	return rows
}

func keyOrder(t *testing.T, line string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("row %q does not open an object: %v", line, err)
	}
	var keys []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, token.(string))
		var skipped json.RawMessage
		if err := decoder.Decode(&skipped); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestOpenLogWritesLevelFilesUnderPluginLogDir(t *testing.T) {
	shared, state := openJail(t)
	var stderr bytes.Buffer
	ctx, closeLog := OpenLog(context.Background(), Settings{Cmd: "harvester", Version: "1.0.0", Stderr: &stderr})
	Logger(ctx).Info("harvest.read", "count", 2)
	Logger(ctx).Warn("harvest.slow", "reason", "retry")
	Logger(ctx).Error("harvest.failed", "err", "upstream refused")
	closeLog(0)

	dir := filepath.Join(shared, "harvester")
	for name, wantEvent := range map[string]string{"info.jsonl": "harvest.read", "warnings.jsonl": "harvest.slow", "errors.jsonl": "harvest.failed"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode=%o", name, info.Mode().Perm())
		}
		rows := readRows(t, filepath.Join(dir, name))
		found := false
		for _, row := range rows {
			found = found || row["event"] == wantEvent
			if row["plugin"] != "harvester" {
				t.Errorf("%s plugin=%v", name, row["plugin"])
			}
			if row["version"] != "1.0.0" {
				t.Errorf("%s version=%v want 1.0.0", name, row["version"])
			}
			if detail, ok := row["detail"].(map[string]any); ok && detail["version"] != nil {
				t.Errorf("%s detail repeats the version: %v", name, detail)
			}
		}
		if !found {
			t.Errorf("%s has no %s row: %v", name, wantEvent, rows)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, name))
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			if got := keyOrder(t, line); strings.Join(got, ",") != strings.Join(contractKeys, ",") {
				t.Errorf("%s keys=%v want %v", name, got, contractKeys)
			}
			if len(line)+1 > 4096 {
				t.Errorf("%s row is %d bytes", name, len(line)+1)
			}
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("dir mode: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(state, "harvester", "logs")); err == nil {
		t.Error("the state fallback was written although PLUGIN_LOG_DIR is set")
	}
	if got := stderr.String(); !strings.Contains(got, "upstream refused") || strings.Contains(got, "harvest.read") || strings.Contains(got, "harvest.slow") {
		t.Errorf("the screen shows only the error, got %q", got)
	}
}

func TestOpenLogFallsBackToTheStateLogs(t *testing.T) {
	_, state := openJail(t)
	t.Setenv("PLUGIN_LOG_DIR", "")
	_, closeLog := OpenLog(context.Background(), Settings{Cmd: "harvester", Version: "1.0.0", Stderr: &bytes.Buffer{}})
	closeLog(0)
	if rows := readRows(t, filepath.Join(state, "harvester", "logs", "info.jsonl")); len(rows) == 0 {
		t.Fatal("no fallback rows")
	}
}

func TestLevelFileOverTheCapMovesAsideWithALogCappedRow(t *testing.T) {
	shared, _ := openJail(t)
	dir := filepath.Join(shared, "harvester")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "info.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "info.jsonl"), 20971521); err != nil {
		t.Fatal(err)
	}
	for n, body := range map[int]string{1: "generation one\n", 5: "generation five\n"} {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("info.jsonl.%d", n)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, closeLog := OpenLog(context.Background(), Settings{Cmd: "harvester", Version: "1.0.0", Stderr: &bytes.Buffer{}})
	closeLog(0)
	if info, err := os.Stat(filepath.Join(dir, "info.jsonl.1")); err != nil || info.Size() != 20971521 {
		t.Fatalf("rotated file: %v %v", info, err)
	}
	// Older generations shift up one; the fifth is the last kept, so the old fifth is gone.
	if raw, err := os.ReadFile(filepath.Join(dir, "info.jsonl.2")); err != nil || string(raw) != "generation one\n" {
		t.Fatalf("info.jsonl.2=%q %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "info.jsonl.6")); err == nil {
		t.Fatal("a sixth generation was kept")
	}
	if rows := readRows(t, filepath.Join(dir, "info.jsonl")); len(rows) == 0 || rows[0]["event"] != "cmd.start" {
		t.Fatalf("the fresh info.jsonl=%v", rows)
	}
	rows := readRows(t, filepath.Join(dir, "warnings.jsonl"))
	if len(rows) != 1 || rows[0]["event"] != "log-capped" || rows[0]["level"] != "warning" ||
		rows[0]["msg"] != "level file exceeded 20971520 bytes; moved aside" || rows[0]["detail"].(map[string]any)["file"] != "info.jsonl" {
		t.Fatalf("warnings=%v", rows)
	}
}

func TestOversizedRowIsShortenedToTheBound(t *testing.T) {
	shared, _ := openJail(t)
	ctx, closeLog := OpenLog(context.Background(), Settings{Cmd: "harvester", Version: "1.0.0", Stderr: &bytes.Buffer{}})
	Logger(ctx).Info("harvest.big", "reason", strings.Repeat("é", 2048), "target", strings.Repeat("x", 2048), "path", strings.Repeat("y", 2048))
	closeLog(0)
	raw, err := os.ReadFile(filepath.Join(shared, "harvester", "info.jsonl"))
	if err != nil || !strings.Contains(string(raw), "harvest.big") {
		t.Fatalf("the long row was not written: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if len(line)+1 > 4096 {
			t.Errorf("row is %d bytes", len(line)+1)
		}
	}
}

func TestUnwritableLogSaysItOncePerFailingStreak(t *testing.T) {
	shared, _ := openJail(t)
	if err := os.WriteFile(shared, []byte("a file where the directory should be"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	ctx, closeLog := OpenLog(context.Background(), Settings{Cmd: "harvester", Version: "1.0.0", Stderr: &stderr})
	Logger(ctx).Info("harvest.one")
	Logger(ctx).Info("harvest.two")
	if got := strings.Count(stderr.String(), "harvester: plugin log"); got != 1 {
		t.Fatalf("streak lines=%d: %q", got, stderr.String())
	}
	// The streak's line names the rows held for the next write: cmd.start, the first of the streak.
	if got := stderr.String(); !strings.Contains(got, "1 row is kept for the next write") {
		t.Fatalf("the streak line does not name the held rows: %q", got)
	}
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	Logger(ctx).Info("harvest.three")
	// The rows held across the failure are written first, in order.
	var events []string
	for _, row := range readRows(t, filepath.Join(shared, "harvester", "info.jsonl")) {
		events = append(events, row["event"].(string))
	}
	if got := strings.Join(events, ","); got != "cmd.start,harvest.one,harvest.two,harvest.three" {
		t.Fatalf("held rows were not written in order: %s", got)
	}
	if err := os.RemoveAll(shared); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte("blocked again"), 0o600); err != nil {
		t.Fatal(err)
	}
	Logger(ctx).Info("harvest.four")
	closeLog(0)
	if got := strings.Count(stderr.String(), "harvester: plugin log"); got != 2 {
		t.Fatalf("a success re-arms the line: %d: %q", got, stderr.String())
	}
}

func TestDebugRecordsGoToTheirOwnLevelFile(t *testing.T) {
	shared, _ := openJail(t)
	ctx, closeLog := OpenLog(context.Background(), Settings{Cmd: "harvester", Version: "1.0.0", Stderr: &bytes.Buffer{}})
	Logger(ctx).Debug("harvest.detail", "step", "parse")
	closeLog(0)
	dir := filepath.Join(shared, "harvester")
	for _, row := range readRows(t, filepath.Join(dir, "info.jsonl")) {
		if row["event"] == "harvest.detail" || row["level"] == "debug" {
			t.Errorf("a debug row landed in info.jsonl: %v", row)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "debug.jsonl"))
	if !strings.Contains(string(raw), `"level":"debug","event":"harvest.detail"`) {
		t.Fatalf("debug.jsonl has no harvest.detail debug row: %q", raw)
	}
}

func TestUndecodableRecordIsAnErrorRowNotSilence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "harvester")
	var stderr bytes.Buffer
	// An empty version is a binary that cannot tell: its rows say unknown.
	if n, err := newLogRows(dir, "", &stderr).Write([]byte("not json\n")); err == nil || n != 0 {
		t.Fatalf("write=%d %v, want a failure", n, err)
	}
	rows := readRows(t, filepath.Join(dir, "errors.jsonl"))
	if len(rows) != 1 || rows[0]["event"] != "log-record-invalid" || !strings.Contains(rows[0]["msg"].(string), "decode record") {
		t.Fatalf("errors=%v", rows)
	}
	if rows[0]["version"] != "unknown" {
		t.Fatalf("version=%v want unknown (%s)", rows[0]["version"], filepath.Join(dir, "errors.jsonl"))
	}
	if got := stderr.String(); !strings.HasPrefix(got, "harvester: log-record-invalid: write plugin log row: decode record") {
		t.Fatalf("screen=%q", got)
	}
}
