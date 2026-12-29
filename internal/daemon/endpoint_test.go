package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/config"
	"github.com/rezzminator/harvester/internal/paths"
	"github.com/rezzminator/harvester/internal/testjail"
)

// endsWithin bounds the wait for a daemon that has to end on its own after a 20ms check interval.
const endsWithin = 20 * time.Second

func TestDetachedDaemonRunsInItsStateFolder(t *testing.T) {
	runtime := daemonFixture(t)
	home := runtime.Paths.Home
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(home, "spawn-record")
	t.Setenv("HARVESTER_SPAWN_BINARY", binary)
	t.Setenv("HARVESTER_SPAWN_RECORD", record)
	installed := filepath.Join(home, ".local", "bin", "harvester")
	if err := os.MkdirAll(filepath.Dir(installed), 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1" = serve ]; then { pwd -P; printf '%s\n' "$PLUGIN_LOG_DIR" "$HARVESTER_HOME_DIR"; } > "$HARVESTER_SPAWN_RECORD"; fi
exec "$HARVESTER_SPAWN_BINARY" "$@"
`
	if err := testjail.WriteExecutable(installed, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// The caller sits beside the home and names it, and the log root, relative to itself.
	caller := filepath.Dir(home)
	t.Chdir(caller)
	t.Setenv(paths.EnvHome, filepath.Base(home))
	logs := filepath.Base(home) + "-logs"
	t.Setenv(paths.EnvPluginLogDir, logs)
	t.Cleanup(func() { os.RemoveAll(filepath.Join(caller, logs)) })
	relative, err := config.LoadRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	relative.Version = "test-v1"
	if _, err := Ensure(t.Context(), relative); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(paths.StateRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if want := state + "\n" + filepath.Join(caller, logs) + "\n" + home + "\n"; string(got) != want {
		t.Errorf("detached daemon started with cwd, log root and home\n%swant\n%s", got, want)
	}
}

// running reports whether pid is a live process; the test's own reaper collects an exited child.
func running(pid int) bool { return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

func endsOnItsOwn(pid int) bool {
	deadline := time.Now().Add(endsWithin)
	for running(pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

func TestDaemonEndsWhenNoClientCanReachIt(t *testing.T) {
	for _, row := range []struct {
		name, why string
		lose      func(t *testing.T, home string)
	}{
		{"socket removed", "its socket is gone", func(t *testing.T, home string) {
			if err := os.Remove(paths.DaemonSocket(home)); err != nil {
				t.Fatal(err)
			}
		}},
		{"socket taken by another daemon", "its socket belongs to another daemon", func(t *testing.T, home string) {
			other := filepath.Join(paths.StateRoot(home), "o")
			listener, err := net.Listen("unix", other)
			if err != nil {
				t.Fatal(err)
			}
			listener.(*net.UnixListener).SetUnlinkOnClose(false)
			t.Cleanup(func() { listener.Close() })
			if err := os.Rename(other, paths.DaemonSocket(home)); err != nil {
				t.Fatal(err)
			}
		}},
		{"state folder deleted", "its socket is gone", func(t *testing.T, home string) {
			// The daemon's stderr outlives the folder through this second name of its log.
			if err := os.Link(paths.DaemonLog(home), filepath.Join(home, "kept.log")); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(paths.StateRoot(home)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			runtime := daemonFixture(t)
			home := runtime.Paths.Home
			t.Setenv("HARVESTER_DAEMON_TEST_ENDPOINT_EVERY", "20ms")
			status, err := Ensure(t.Context(), runtime)
			if err != nil {
				t.Fatal(err)
			}
			// Registered after the fixture's Stop, so it runs first: the Stop then meets no stranger's socket.
			t.Cleanup(func() {
				if running(status.PID) {
					_ = syscall.Kill(status.PID, syscall.SIGKILL)
				}
				if row.why == "its socket belongs to another daemon" {
					if _, err := os.Lstat(paths.DaemonSocket(home)); err != nil {
						t.Errorf("the other daemon's socket was not left in place: %v", err)
					}
					_ = os.Remove(paths.DaemonSocket(home))
				}
			})
			row.lose(t, home)
			if !endsOnItsOwn(status.PID) {
				t.Fatalf("daemon %d still runs %s after its endpoint was lost", status.PID, endsWithin)
			}
			logs, err := filepath.Glob(filepath.Join(paths.LogDir(home), "*"))
			if err != nil {
				t.Fatal(err)
			}
			if row.name == "state folder deleted" {
				// The exit is awaited: a row written on the way out would have brought the folder back.
				if _, err := os.Lstat(paths.StateRoot(home)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the deleted state folder is back: %v", err)
				}
				logs = []string{filepath.Join(home, "kept.log")}
			}
			var written strings.Builder
			for _, path := range logs {
				content, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				written.Write(content)
			}
			if want := "harvester daemon ends: no client can reach it, " + row.why; !strings.Contains(written.String(), want) {
				t.Errorf("logs %v lack %q:\n%s", logs, want, written.String())
			}
		})
	}
}

func TestDaemonServingARequestOutlivesItsLostSocket(t *testing.T) {
	cfg := daemonFixture(t)
	previous := endpointCheckEvery
	endpointCheckEvery = 5 * time.Millisecond
	t.Cleanup(func() { endpointCheckEvery = previous })
	entered, release := make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, "finished")
	})
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { done <- serve(ctx, cfg, testjail.HangLimit, testjail.HangLimit, handler) }()
	ready, cancelReady := context.WithTimeout(t.Context(), testjail.HangLimit)
	defer cancelReady()
	for {
		if _, err := Status(ready, cfg); err == nil {
			break
		} else if ready.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	socket := paths.DaemonSocket(cfg.Paths.Home)
	client := unixClient(socket)
	defer client.CloseIdleConnections()
	answer := make(chan string, 1)
	go func() {
		response, err := client.Post("http://localhost/mcp", "application/json", strings.NewReader("{}"))
		if err != nil {
			answer <- err.Error()
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answer <- string(body) + errorText(err)
	}()
	<-entered
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	// Forty checks' worth of a lost socket, far past the misses that end an idle daemon.
	select {
	case err := <-done:
		t.Fatalf("daemon ended while serving a request: %v", err)
	case <-time.After(40 * endpointCheckEvery):
	}
	close(release)
	if got := <-answer; got != "finished" {
		t.Errorf("request answer = %q, want %q", got, "finished")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve = %v, want a graceful shutdown", err)
		}
	case <-time.After(endsWithin):
		t.Fatal("idle daemon kept running without its socket")
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestEndpointGoneTellsLostFromUnknown(t *testing.T) {
	folder := t.TempDir()
	socket, other, file := filepath.Join(folder, "daemon.sock"), filepath.Join(folder, "other"), filepath.Join(folder, "file")
	for _, path := range []string{socket, other, file} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	own, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, path, want string }{
		{"its own socket", socket, ""},
		{"removed", filepath.Join(folder, "absent"), "its socket is gone"},
		{"replaced", other, "its socket belongs to another daemon"},
		{"unreadable is unknown", filepath.Join(file, "daemon.sock"), ""},
	} {
		if got := endpointGone(row.path, own); got != row.want {
			t.Errorf("%s: endpointGone = %q, want %q", row.name, got, row.want)
		}
	}
}

func TestEndpointWatchEndsOnlyAfterConsecutiveIdleMisses(t *testing.T) {
	type look struct{ gone, busy bool }
	lost, present, busy := look{gone: true}, look{}, look{gone: true, busy: true}
	for _, row := range []struct {
		name  string
		looks []look
		want  bool
	}{
		{"four misses", []look{lost, lost, lost, lost}, false},
		{"five misses", []look{lost, lost, lost, lost, lost}, true},
		{"the endpoint back resets", []look{lost, lost, lost, lost, present, lost}, false},
		{"a served request resets", []look{lost, lost, lost, lost, busy, lost}, false},
		{"busy through five misses", []look{busy, busy, busy, busy, busy}, false},
	} {
		var watch endpointWatch
		got := false
		for _, l := range row.looks {
			got = watch.observe(l.gone, l.busy)
		}
		if got != row.want {
			t.Errorf("%s: ends = %v, want %v", row.name, got, row.want)
		}
	}
}
