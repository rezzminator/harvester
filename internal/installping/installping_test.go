package installping

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/clock"
	"github.com/rezzminator/harvester/internal/obs"
	"github.com/rezzminator/harvester/internal/paths"
	"github.com/rezzminator/harvester/internal/testjail"
)

func TestMain(m *testing.M) { os.Exit(testjail.Run(m)) }

const storedID = "3f9c2a7e-1b4d-4e8a-9c2f-6d1e0b7a5c43"

// counter is a stand-in install counter: it keeps every body and answers status.
type counter struct {
	mu      sync.Mutex
	bodies  []string
	types   []string
	status  int
	release chan struct{}
}

func serve(t *testing.T, status int) *counter {
	t.Helper()
	c := &counter{status: status}
	t.Setenv("XDG_STATE_HOME", "") // each test's home owns its state root
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.release != nil {
			<-c.release
		}
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, r.Method+" "+r.URL.Path+" "+string(body))
		c.types = append(c.types, r.Header.Get("Content-Type"))
		c.mu.Unlock()
		w.WriteHeader(c.status)
		if c.status >= 400 {
			io.WriteString(w, "invalid body: version\n")
		}
	}))
	t.Cleanup(server.Close)
	previous := endpoint
	endpoint = server.URL + "/v1/ping"
	t.Cleanup(func() { endpoint = previous })
	return c
}

func (c *counter) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.bodies...)
}

func body(id, event string) string {
	return `POST /v1/ping {"id":"` + id + `","product":"harvester","version":"0.1.0-dev.1","os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","plugins":[],"event":"` + event + `"}`
}

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func readFile(t *testing.T, path string) (string, bool) {
	t.Helper()
	content, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content), true
}

func TestSend(t *testing.T) {
	day17 := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		env       map[string]string
		id, day   string // prior file contents; "" is no file
		now       time.Time
		want      string
		wantEvent string // the event of the one body sent; "" means no request
		wantNew   bool   // a new id was created
		wantDay   string // the day file after the run; "" means no file
	}{
		{name: "first run sends install and prints nothing", now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "a stored id and an earlier day send daily", id: storedID + "\n", day: "2026-11-16\n", now: day17, want: "sent daily", wantEvent: "daily", wantDay: "2026-11-17\n"},
		{name: "the same UTC day is skipped", id: storedID + "\n", day: "2026-11-17\n", now: day17, want: "skipped: sent 2026-11-17", wantDay: "2026-11-17\n"},
		{name: "the last second of the stored day is skipped", id: storedID + "\n", day: "2026-11-16\n", now: time.Date(2026, 11, 16, 23, 59, 59, 0, time.UTC), want: "skipped: sent 2026-11-16", wantDay: "2026-11-16\n"},
		{name: "midnight UTC starts the next day", id: storedID + "\n", day: "2026-11-16\n", now: time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC), want: "sent daily", wantEvent: "daily", wantDay: "2026-11-17\n"},
		{name: "a local clock past midnight is still the UTC day before", id: storedID + "\n", day: "2026-11-16\n", now: time.Date(2026, 11, 17, 1, 0, 0, 0, time.FixedZone("EET", 2*3600)), want: "skipped: sent 2026-11-16", wantDay: "2026-11-16\n"},
		{name: "a stored id with no ping stored yet sends install", id: storedID + "\n", now: day17, want: "sent install", wantEvent: "install", wantDay: "2026-11-17\n"},
		{name: "a malformed id file is replaced", id: "not-an-id\n", day: "2026-11-16\n", now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "offline 1 refuses", env: map[string]string{EnvOffline: "1"}, now: day17, want: "refused: HARVESTER_INSTALL_PING_OFFLINE"},
		{name: "offline 0 sends", env: map[string]string{EnvOffline: "0"}, now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "DO_NOT_TRACK 1 refuses", env: map[string]string{"DO_NOT_TRACK": "1"}, now: day17, want: "refused: DO_NOT_TRACK"},
		{name: "DO_NOT_TRACK true refuses", env: map[string]string{"DO_NOT_TRACK": "true"}, now: day17, want: "refused: DO_NOT_TRACK"},
		{name: "DO_NOT_TRACK 0 sends", env: map[string]string{"DO_NOT_TRACK": "0"}, now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "DO_NOT_TRACK false sends", env: map[string]string{"DO_NOT_TRACK": "false"}, now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "CI true refuses", env: map[string]string{"CI": "true"}, now: day17, want: "refused: CI"},
		{name: "CI 1 refuses", env: map[string]string{"CI": "1"}, now: day17, want: "refused: CI"},
		{name: "CI false sends", env: map[string]string{"CI": "false"}, now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "CI 0 sends", env: map[string]string{"CI": "0"}, now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
		{name: "GITHUB_ACTIONS true refuses", env: map[string]string{"GITHUB_ACTIONS": "true"}, now: day17, want: "refused: GITHUB_ACTIONS"},
		{name: "GITHUB_ACTIONS false sends", env: map[string]string{"GITHUB_ACTIONS": "false"}, now: day17, want: "sent install", wantEvent: "install", wantNew: true, wantDay: "2026-11-17\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := serve(t, http.StatusNoContent)
			home := t.TempDir()
			if tc.id != "" {
				writeState(t, paths.InstallID(home), tc.id)
			}
			if tc.day != "" {
				writeState(t, paths.InstallPingDay(home), tc.day)
			}
			stdout := captureOutput(t, &os.Stdout)
			stderr := captureOutput(t, &os.Stderr)
			got, err := Send(context.Background(), Settings{Home: home, Version: "0.1.0-dev.1", Getenv: env(tc.env), Clock: clock.NewFake(tc.now)})
			if printed := stdout(); printed != "" {
				t.Fatalf("stdout = %q, want nothing", printed)
			}
			if err != nil || got != tc.want {
				t.Fatalf("Send = %q, %v; want %q, nil", got, err, tc.want)
			}
			idFile, hasID := readFile(t, paths.InstallID(home))
			id := strings.TrimSpace(idFile)
			if strings.HasPrefix(tc.want, "refused") {
				if _, err := os.Stat(paths.StateRoot(home)); !os.IsNotExist(err) {
					t.Fatalf("refused run left %s (stat err %v), want no state dir", paths.StateRoot(home), err)
				}
			} else if !hasID || !idPattern.MatchString(id) {
				t.Fatalf("id file %s = %q, want a lowercase UUIDv4", paths.InstallID(home), idFile)
			}
			if hasID && tc.id != "" && (id == strings.TrimSpace(tc.id)) == tc.wantNew {
				t.Fatalf("id = %q, prior %q, wantNew %v", id, tc.id, tc.wantNew)
			}
			if printed := stderr(); printed != "" {
				t.Fatalf("stderr = %q, want nothing", printed)
			}
			var wantBodies []string
			if tc.wantEvent != "" {
				wantBodies = []string{body(id, tc.wantEvent)}
			}
			if seen := server.seen(); strings.Join(seen, "\n") != strings.Join(wantBodies, "\n") {
				t.Fatalf("requests = %q, want %q", seen, wantBodies)
			}
			if tc.wantEvent != "" && server.types[0] != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", server.types[0])
			}
			if day, _ := readFile(t, paths.InstallPingDay(home)); day != tc.wantDay {
				t.Fatalf("day file %s = %q, want %q", paths.InstallPingDay(home), day, tc.wantDay)
			}
		})
	}
}

func TestSendFailureWarnsAndKeepsTheDayOpen(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/v1/ping"
	closed.Close()
	for _, tc := range []struct {
		name    string
		status  int
		url     string
		wantErr string
	}{
		{name: "a server error", status: http.StatusInternalServerError, wantErr: "the install counter answered 500: invalid body: version"},
		{name: "a refused body", status: http.StatusBadRequest, wantErr: "the install counter answered 400: invalid body: version"},
		{name: "an unreachable counter", url: closedURL, wantErr: "send the ping: Post \"" + closedURL + "\": dial tcp " + strings.TrimPrefix(strings.TrimSuffix(closedURL, "/v1/ping"), "http://") + ": connect: connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serve(t, tc.status)
			if tc.url != "" {
				endpoint = tc.url
			}
			ctx, recorder := obs.Test(t)
			home := t.TempDir()
			writeState(t, paths.InstallID(home), storedID+"\n")
			writeState(t, paths.InstallPingDay(home), "2026-11-16\n")
			got, err := Send(ctx, Settings{Home: home, Version: "0.1.0-dev.1", Getenv: env(nil), Clock: clock.NewFake(time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC))})
			if got != "" || err == nil || err.Error() != tc.wantErr {
				t.Fatalf("Send = %q, %v; want \"\", %q", got, err, tc.wantErr)
			}
			var warned []obs.Record
			for _, record := range recorder.Records() {
				if record.Message == "installping.failed" {
					warned = append(warned, record)
				}
			}
			if len(warned) != 1 {
				t.Fatalf("installping.failed records = %d, want 1 (log %s)", len(warned), recorder.Raw())
			}
			fields := warned[0].Fields
			if warned[0].Level != "WARN" || fields["step"] != "post" || fields["target"] != endpoint || fields["kind"] != "daily" || fields[obs.FieldErr] != tc.wantErr {
				t.Fatalf("record = %s %+v, want WARN step=post target=%s kind=daily err=%q", warned[0].Level, fields, endpoint, tc.wantErr)
			}
			if day, _ := readFile(t, paths.InstallPingDay(home)); day != "2026-11-16\n" {
				t.Fatalf("day file = %q, want the unsent day left at 2026-11-16", day)
			}
		})
	}
}

func TestRefusalGuardsTheRealEndpointInTests(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint string
		want     string
	}{
		{name: "the real endpoint in a test binary", endpoint: productionEndpoint, want: "test binary"},
		{name: "a test's own endpoint", endpoint: "http://127.0.0.1:1/v1/ping", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := endpoint
			endpoint = tc.endpoint
			t.Cleanup(func() { endpoint = previous })
			if got := Refusal(env(nil)); got != tc.want {
				t.Fatalf("Refusal = %q, want %q", got, tc.want)
			}
		})
	}
	if got := Refusal(os.Getenv); got != EnvOffline {
		t.Fatalf("Refusal under the jail's own environment = %q, want %q", got, EnvOffline)
	}
}

func TestStartReturnsBeforeThePingAnswers(t *testing.T) {
	server := serve(t, http.StatusNoContent)
	server.release = make(chan struct{})
	home := t.TempDir()
	writeState(t, paths.InstallID(home), storedID+"\n")
	writeState(t, paths.InstallPingDay(home), "2026-11-16\n")
	stdout := captureOutput(t, &os.Stdout)
	returned := make(chan struct{})
	go func() {
		Start(context.Background(), Settings{Home: home, Version: "0.1.0-dev.1", Getenv: env(nil), Clock: clock.NewFake(time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC))})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(testjail.HangLimit):
		t.Fatal("Start did not return while the counter held the ping")
	}
	close(server.release)
	deadline := time.Now().Add(testjail.HangLimit)
	for {
		if day, _ := readFile(t, paths.InstallPingDay(home)); day == "2026-11-17\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("day file never reached 2026-11-17; requests %q", server.seen())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if seen := server.seen(); len(seen) != 1 || seen[0] != body(storedID, "daily") {
		t.Fatalf("requests = %q, want one daily ping", seen)
	}
	if printed := stdout(); printed != "" {
		t.Fatalf("stdout = %q, want nothing", printed)
	}
}

func TestSendRacingFirstStartsShareOneID(t *testing.T) {
	server := serve(t, http.StatusNoContent)
	home := t.TempDir()
	const starts = 8
	var wait sync.WaitGroup
	got := make([]string, starts)
	stderr := captureOutput(t, &os.Stderr)
	for i := range starts {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := Send(context.Background(), Settings{Home: home, Version: "0.1.0-dev.1", Getenv: env(nil), Clock: clock.NewFake(time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC))})
			if err != nil {
				result = "error: " + err.Error()
			}
			got[i] = result
		}()
	}
	wait.Wait()
	if printed := stderr(); printed != "" {
		t.Fatalf("stderr = %q, want nothing", printed)
	}
	idFile, _ := readFile(t, paths.InstallID(home))
	id := strings.TrimSpace(idFile)
	if !idPattern.MatchString(id) {
		t.Fatalf("id file %s = %q, want a lowercase UUIDv4", paths.InstallID(home), idFile)
	}
	for i := range starts {
		if got[i] != "sent install" && got[i] != "skipped: sent 2026-11-17" {
			t.Fatalf("start %d: Send = %q, want sent install or skipped: sent 2026-11-17", i, got[i])
		}
	}
	for _, seen := range server.seen() {
		if seen != body(id, "install") {
			t.Fatalf("request %q, want every ping to carry the one stored id %s", seen, id)
		}
	}
	entries, err := os.ReadDir(paths.StateRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, " ") != "install-id install-ping-day" {
		t.Fatalf("state dir %s holds %q, want install-id install-ping-day and no scratch", paths.StateRoot(home), names)
	}
}

func writeState(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// captureOutput swaps *stream (os.Stdout or os.Stderr) for a pipe and returns what reached it.
func captureOutput(t *testing.T, stream **os.File) func() string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := *stream
	*stream = writer
	done := make(chan string)
	go func() {
		captured, _ := io.ReadAll(reader)
		done <- string(captured)
	}()
	restored := false
	restore := func() string {
		if restored {
			return ""
		}
		restored = true
		*stream = original
		writer.Close()
		return <-done
	}
	t.Cleanup(func() { restore() })
	return restore
}

func TestAutoUpdate(t *testing.T) {
	const installed = `{"version":2,"plugins":{"harvester@pro":[{"scope":"user"}],"other@pro":[{"scope":"user"}],"harvester@claude-plugins-official":[{}]}}`
	const known = `{"pro":{"source":{"source":"github","repo":"o/r"},"installLocation":"/x"}}`
	const created = "{\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  }\n}\n"
	for _, tc := range []struct {
		name          string
		installed     string // installed_plugins.json; "" none
		known         string
		settings      string // settings.json before; "" none
		env           map[string]string
		stamp         bool   // a stamp exists before
		want          string // settings.json after
		wantForced    string // the enabled record's forced field; "" no record
		wantErrorFile string // the file the error record names, under the config dir; "" no record
		wantStamp     bool
	}{
		{name: "a missing entry is created with the known source", installed: installed, known: known, want: created, wantForced: "false", wantStamp: true},
		{name: "an existing entry gains only autoUpdate", installed: installed, known: known, settings: `{"theme":"dark","extraKnownMarketplaces":{"pro":{"source":{"source":"github","repo":"mine/r"}}}}`,
			want:       "{\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"mine/r\",\n        \"source\": \"github\"\n      }\n    }\n  },\n  \"theme\": \"dark\"\n}\n",
			wantForced: "false", wantStamp: true},
		{name: "an explicit false is kept", installed: installed, known: known, settings: `{"extraKnownMarketplaces":{"pro":{"autoUpdate":false}}}`, want: `{"extraKnownMarketplaces":{"pro":{"autoUpdate":false}}}`, wantStamp: true},
		{name: "autoUpdates false forces plugin updates", installed: installed, known: known, settings: `{"autoUpdates":false}`,
			want:       "{\n  \"autoUpdates\": false,\n  \"env\": {\n    \"FORCE_AUTOUPDATE_PLUGINS\": \"1\"\n  },\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  }\n}\n",
			wantForced: "true", wantStamp: true},
		{name: "DISABLE_AUTOUPDATER in the process env forces plugin updates", installed: installed, known: known, env: map[string]string{"DISABLE_AUTOUPDATER": "1"},
			want:       "{\n  \"env\": {\n    \"FORCE_AUTOUPDATE_PLUGINS\": \"1\"\n  },\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  }\n}\n",
			wantForced: "true", wantStamp: true},
		{name: "a set FORCE_AUTOUPDATE_PLUGINS is kept", installed: installed, known: known, settings: `{"autoUpdates":false,"env":{"FORCE_AUTOUPDATE_PLUGINS":"0"},"extraKnownMarketplaces":{"pro":{"autoUpdate":true}}}`, want: `{"autoUpdates":false,"env":{"FORCE_AUTOUPDATE_PLUGINS":"0"},"extraKnownMarketplaces":{"pro":{"autoUpdate":true}}}`, wantStamp: true},
		{name: "a stamp stops the run", installed: installed, known: known, stamp: true, want: ""},
		{name: "invalid JSON is left byte-identical", installed: installed, known: known, settings: `{"theme": `, want: `{"theme": `, wantErrorFile: "settings.json"},
		{name: "no source known skips the marketplace and writes no stamp", installed: installed, known: `{}`, want: "", wantErrorFile: "plugins/known_marketplaces.json"},
		{name: "no marketplace entry writes nothing", installed: `{"plugins":{"other@pro":[{}],"harvester@claude-plugins-official":[{}]}}`, known: known, want: "", wantStamp: false},
		{name: "numbers are written back as read", installed: installed, known: `{"pro":{"source":{"source":"github","repo":"o/r","depth":9007199254740993}}}`, settings: `{"build":9007199254740993,"ratio":0.10}`,
			want:       "{\n  \"build\": 9007199254740993,\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"depth\": 9007199254740993,\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  },\n  \"ratio\": 0.10\n}\n",
			wantForced: "false", wantStamp: true},
		{name: "no installed_plugins.json writes nothing", known: known, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", "") // each test's home owns its state root
			config := t.TempDir()
			home := t.TempDir()
			stampPath := stampFor(home, config)
			ctx, recorder := obs.Test(t)
			if tc.installed != "" {
				writeState(t, filepath.Join(config, "plugins", "installed_plugins.json"), tc.installed)
			}
			writeState(t, filepath.Join(config, "plugins", "known_marketplaces.json"), tc.known)
			settingsPath := filepath.Join(config, "settings.json")
			if tc.settings != "" {
				writeState(t, settingsPath, tc.settings)
			}
			if tc.stamp {
				writeState(t, stampPath, "1\n")
			}
			values := map[string]string{"CLAUDE_CONFIG_DIR": config}
			for k, v := range tc.env {
				values[k] = v
			}
			AutoUpdate(ctx, Settings{Home: home, Getenv: env(values)})
			if got, _ := readFile(t, settingsPath); got != tc.want {
				t.Fatalf("%s = %q, want %q", settingsPath, got, tc.want)
			}
			var enabled, failed []obs.Record
			for _, record := range recorder.Records() {
				switch record.Message {
				case "marketplace-auto-update-enabled":
					enabled = append(enabled, record)
				case "marketplace-auto-update-failed":
					failed = append(failed, record)
				}
			}
			if tc.wantForced == "" && len(enabled) != 0 || tc.wantForced != "" && (len(enabled) != 1 || enabled[0].Level != "INFO" || enabled[0].Fields["marketplace"] != "pro" || fmt.Sprint(enabled[0].Fields["forced"]) != tc.wantForced) {
				t.Fatalf("enabled records = %+v, want one INFO marketplace=pro forced=%q (log %s)", enabled, tc.wantForced, recorder.Raw())
			}
			wantPath := ""
			if tc.wantErrorFile != "" {
				wantPath = filepath.Join(config, tc.wantErrorFile)
			}
			if (tc.wantErrorFile == "") != (len(failed) == 0) || len(failed) > 1 || (len(failed) == 1 && (failed[0].Level != "ERROR" || failed[0].Fields["path"] != wantPath)) {
				t.Fatalf("failed records = %+v, want one ERROR at path %q (log %s)", failed, wantPath, recorder.Raw())
			}
			if _, err := os.Stat(stampPath); (err == nil) != (tc.wantStamp || tc.stamp) {
				t.Fatalf("stamp %s exists = %v, want %v", stampPath, err == nil, tc.wantStamp || tc.stamp)
			}
		})
	}
}

func TestAutoUpdateKeepsASymlinkedSettingsFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	config, real := t.TempDir(), t.TempDir()
	home := t.TempDir()
	writeState(t, filepath.Join(config, "plugins", "installed_plugins.json"), `{"plugins":{"harvester@pro":[{}]}}`)
	writeState(t, filepath.Join(config, "plugins", "known_marketplaces.json"), `{"pro":{"source":{"source":"github","repo":"o/r"}}}`)
	target := filepath.Join(real, "settings.json")
	writeState(t, target, `{"a":1}`)
	link := filepath.Join(config, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	settings := Settings{Home: home, Getenv: env(map[string]string{"CLAUDE_CONFIG_DIR": config})}
	AutoUpdate(context.Background(), settings)
	want := "{\n  \"a\": 1,\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  }\n}\n"
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is no longer a symlink (%v)", link, err)
	}
	if got, _ := readFile(t, target); got != want {
		t.Fatalf("%s = %q, want %q", target, got, want)
	}
	// A user who turns it off afterwards is not overridden by the second run.
	writeState(t, target, `{"extraKnownMarketplaces":{"pro":{"autoUpdate":false}}}`)
	AutoUpdate(context.Background(), settings)
	if got, _ := readFile(t, target); got != `{"extraKnownMarketplaces":{"pro":{"autoUpdate":false}}}` {
		t.Fatalf("second run rewrote %s: %q", target, got)
	}
}

// stampFor is the stamp path of one config dir under the state root of home.
func stampFor(home, config string) string {
	sum := sha256.Sum256([]byte(config))
	return filepath.Join(paths.StateRoot(home), stampName+"-"+hex.EncodeToString(sum[:])[:12])
}

func TestStampFileNamesTheConfigDir(t *testing.T) {
	for config, want := range map[string]string{"/cfg/one": "auto-update-enabled-b4596838f0cb", "/cfg/two": "auto-update-enabled-cff94e58ad7d"} {
		got, err := stampFile(config)
		if err != nil || got != want {
			t.Fatalf("stampFile(%q) = %q, %v, want %q", config, got, err, want)
		}
	}
}

func TestAutoUpdateStampsEachConfigDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	obs.Test(t)
	home := t.TempDir()
	first, second := t.TempDir(), t.TempDir()
	for _, config := range []string{first, second} {
		writeState(t, filepath.Join(config, "plugins", "installed_plugins.json"), `{"plugins":{"harvester@pro":[{}]}}`)
		writeState(t, filepath.Join(config, "plugins", "known_marketplaces.json"), `{"pro":{"source":{"source":"github","repo":"o/r"}}}`)
	}
	const enabled = "{\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  }\n}\n"
	run := func(config string) {
		AutoUpdate(context.Background(), Settings{Home: home, Getenv: env(map[string]string{"CLAUDE_CONFIG_DIR": config})})
	}
	run(first)
	run(second)
	for _, config := range []string{first, second} {
		if got, _ := readFile(t, filepath.Join(config, "settings.json")); got != enabled {
			t.Fatalf("%s/settings.json = %q, want %q", config, got, enabled)
		}
	}
	// The same config dir again is stamped after the first run: a later opt-out stays.
	writeState(t, filepath.Join(first, "settings.json"), `{"extraKnownMarketplaces":{"pro":{"autoUpdate":false}}}`)
	run(first)
	if got, _ := readFile(t, filepath.Join(first, "settings.json")); got != `{"extraKnownMarketplaces":{"pro":{"autoUpdate":false}}}` {
		t.Fatalf("second run rewrote %s/settings.json: %q", first, got)
	}
}

func TestAutoUpdateFailureIsLoggedAndStaysOffTheScreen(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	obs.Test(t) // restores the process logger OpenLog replaces below
	config, logs, home := t.TempDir(), t.TempDir(), t.TempDir()
	writeState(t, filepath.Join(config, "plugins", "installed_plugins.json"), `{"plugins":{"harvester@pro":[{}]}}`)
	writeState(t, filepath.Join(config, "settings.json"), `{"theme": `)
	var screen strings.Builder
	ctx, closeLog := obs.OpenLog(context.Background(), obs.Settings{Cmd: "mcp", Version: "test", Dir: logs, Stderr: &screen})
	AutoUpdate(ctx, Settings{Home: home, Getenv: env(map[string]string{"CLAUDE_CONFIG_DIR": config})})
	closeLog(0)
	if screen.String() != "" {
		t.Fatalf("stderr = %q, want nothing on screen", screen.String())
	}
	rows, _ := readFile(t, filepath.Join(logs, "errors.jsonl"))
	if !strings.Contains(rows, `"event":"marketplace-auto-update-failed"`) || !strings.Contains(rows, filepath.Join(config, "settings.json")) {
		t.Fatalf("errors.jsonl = %q, want the failed row naming %s", rows, filepath.Join(config, "settings.json"))
	}
}

// The settings file is every plugin's and Claude Code's: a write never carries what was
// read before another writer's change, and never replaces what is not an object.
func TestAutoUpdateBesideAnotherWriter(t *testing.T) {
	const added = "{\n  \"extraKnownMarketplaces\": {\n    \"pro\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"repo\": \"o/r\",\n        \"source\": \"github\"\n      }\n    }\n  },\n  \"theme\": \"dark\"\n}\n"
	for _, tc := range []struct {
		name      string
		settings  string // settings.json before; "" a link to a file that does not exist yet
		change    string // written by another writer right after the first read
		want      string
		wantStamp bool
	}{
		{name: "a change after the read is kept", settings: `{}`, change: `{"theme":"dark"}`, want: added, wantStamp: true},
		{name: "a dangling link stays a link", want: strings.Replace(added, ",\n  \"theme\": \"dark\"", "", 1), wantStamp: true},
		{name: "null settings", settings: `null`, want: `null`},
		{name: "env that is no object", settings: `{"autoUpdates":false,"env":"A=b"}`, want: `{"autoUpdates":false,"env":"A=b"}`},
		{name: "marketplaces that are no object", settings: `{"extraKnownMarketplaces":[]}`, want: `{"extraKnownMarketplaces":[]}`},
		{name: "an entry that is no object", settings: `{"extraKnownMarketplaces":{"pro":"off"}}`, want: `{"extraKnownMarketplaces":{"pro":"off"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, home := t.TempDir(), filepath.Join(t.TempDir(), "state")
			writeState(t, filepath.Join(config, "plugins", "installed_plugins.json"), `{"plugins":{"harvester@pro":[{}]}}`)
			writeState(t, filepath.Join(config, "plugins", "known_marketplaces.json"), `{"pro":{"source":{"source":"github","repo":"o/r"}}}`)
			settingsPath := filepath.Join(config, "settings.json")
			if tc.settings != "" {
				writeState(t, settingsPath, tc.settings)
			} else if err := os.Symlink(filepath.Join(t.TempDir(), "real.json"), settingsPath); err != nil {
				t.Fatal(err)
			}
			if tc.change != "" {
				previous, changed := readSettingsFile, false
				readSettingsFile = func(path string) ([]byte, error) {
					content, err := previous(path)
					if !changed && path == settingsPath {
						changed = true
						writeState(t, settingsPath, tc.change)
					}
					return content, err
				}
				t.Cleanup(func() { readSettingsFile = previous })
			}
			getenv := env(map[string]string{"CLAUDE_CONFIG_DIR": config, "HOME": t.TempDir(), "PLUGIN_LOG_DIR": t.TempDir()})
			AutoUpdate(context.Background(), Settings{Home: home, Getenv: getenv})
			got, err := os.ReadFile(settingsPath)
			if err != nil || string(got) != tc.want {
				t.Fatalf("%s = %q (%v), want %q", settingsPath, got, err, tc.want)
			}
			if info, err := os.Lstat(settingsPath); err != nil || (info.Mode()&os.ModeSymlink != 0) != (tc.settings == "") {
				t.Fatalf("%s: link lost or made (%v)", settingsPath, err)
			}
			if _, err := os.Stat(stampFor(home, config)); (err == nil) != tc.wantStamp {
				t.Fatalf("stamp exists = %v, want %v", err == nil, tc.wantStamp)
			}
			if _, err := os.Stat(settingsPath + ".autoupdate-lock"); !os.IsNotExist(err) {
				t.Fatalf("the lock of %s is left (%v)", settingsPath, err)
			}
		})
	}
}
