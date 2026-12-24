package daemon

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/config"
	"github.com/rezzminator/harvester/internal/paths"
	"github.com/rezzminator/harvester/internal/testjail"
)

// oldDaemon serves version in this process, its bytes named digest, one admitted call held open until
// release closes. answered then carries what that call read.
func oldDaemon(t *testing.T, cfg config.Runtime, digest string) (release chan struct{}, answered chan string) {
	t.Helper()
	real := executableDigest
	executableDigest = func() (string, error) { return digest, nil }
	entered := make(chan struct{})
	release, answered = make(chan struct{}), make(chan string, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Late") != "" {
			_, _ = io.WriteString(w, "late call")
			return
		}
		close(entered)
		<-release
		_, _ = io.WriteString(w, "finished on the old daemon")
	})
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- serve(ctx, cfg, time.Second, testjail.HangLimit, handler) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	ready, cancelReady := context.WithTimeout(t.Context(), testjail.HangLimit)
	defer cancelReady()
	for {
		_, err := Status(ready, cfg)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrDaemonAbsent) || ready.Err() != nil {
			t.Fatalf("old daemon did not start: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	executableDigest = real
	go func() {
		client := unixClient(paths.DaemonSocket(cfg.Paths.Home))
		defer client.CloseIdleConnections()
		response, err := client.Post("http://localhost/mcp", "application/json", strings.NewReader("{}"))
		if err != nil {
			answered <- "error: " + err.Error()
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			answered <- "error: " + err.Error()
			return
		}
		answered <- string(body)
	}()
	<-entered
	return release, answered
}

// TestReplaceSwapsAnotherBuildHot: a daemon of another version, or of the same version with other
// bytes, hands off to the replacing executable while a call it admitted still runs; that call finishes
// on it, and the running daemon is a real second process carrying the new version and bytes.
func TestReplaceSwapsAnotherBuildHot(t *testing.T) {
	for _, row := range []struct{ name, running, installed, digest string }{
		{"older version", "0.5.4", "0.6.0", ""},
		{"newer version", "0.7.0", "0.6.0", "other bytes"},
		{"same version, other bytes", "0.6.0", "0.6.0", "other bytes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := daemonFixture(t)
			cfg.Version = row.running
			release, answered := oldDaemon(t, cfg, row.digest)
			t.Setenv("HARVESTER_DAEMON_TEST_VERSION", row.installed)
			cfg.Version = row.installed
			digest, err := executableDigest()
			if err != nil {
				t.Fatal(err)
			}
			result, err := Replace(t.Context(), cfg)
			if err != nil {
				close(release)
				t.Fatal(err)
			}
			select {
			case body := <-answered:
				t.Errorf("the admitted call ended before the swap did: %q", body)
			default:
			}
			if result.State != ReplaceReplaced || result.PreviousVersion != row.running || result.Daemon == nil {
				t.Fatalf("replacement = %+v, want %s from %s", result, ReplaceReplaced, row.running)
			}
			running, err := Status(t.Context(), cfg)
			if err != nil || running.Version != row.installed || running.ExecutableSHA256 != digest || running.PID == os.Getpid() {
				t.Errorf("running daemon = %+v err=%v, want %s bytes %s in another process", running, err, row.installed, digest)
			}
			close(release)
			if body := <-answered; body != "finished on the old daemon" {
				t.Errorf("admitted call answered %q", body)
			}
			again, err := Replace(t.Context(), cfg)
			if err != nil || again.State != ReplaceCurrent || again.Daemon.PID != running.PID {
				t.Errorf("second replacement = %+v err=%v, want pid %d left alone", again, err, running.PID)
			}
		})
	}
}

// TestReplaceStartsNoUnwantedDaemon: with none running only the external gateway makes one start.
func TestReplaceStartsNoUnwantedDaemon(t *testing.T) {
	cfg := daemonFixture(t)
	result, err := Replace(t.Context(), cfg)
	if err != nil || result.State != ReplaceAbsent || result.Daemon != nil {
		t.Fatalf("replacement = %+v err=%v, want %s", result, err, ReplaceAbsent)
	}
	if _, err := Status(t.Context(), cfg); !errors.Is(err, ErrDaemonAbsent) {
		t.Fatalf("status = %v, want %v", err, ErrDaemonAbsent)
	}
	external := `{"search":{"enabled":false},"external":{"enabled":true,"host":"127.0.0.1","port":` + freePort(t) +
		`,"publicURL":"http://127.0.0.1","auth":{"passphrase":"fixture gateway passphrase"},"stateDir":"` + filepath.Join(cfg.Paths.Home, "gateway") + `"}}`
	if err := os.WriteFile(cfg.Config.Path, []byte(external), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = Replace(t.Context(), cfg)
	if err != nil || result.State != ReplaceStarted || result.Daemon == nil || !result.Daemon.Gateway {
		t.Fatalf("replacement = %+v err=%v, want %s with the gateway", result, err, ReplaceStarted)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	_, port, err := net.SplitHostPort(probe.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// TestHandoffAnswersACallAlreadyOnItsWay: a call sent on a connection dialled before the handoff, after
// the daemon gave its socket up, is answered by it, and the answer closes the connection so the
// client's next call dials the successor.
func TestHandoffAnswersACallAlreadyOnItsWay(t *testing.T) {
	previous := handoffGrace
	handoffGrace = testjail.HangLimit // the daemon's end cuts it short; a slow test never outlives it
	t.Cleanup(func() { handoffGrace = previous })
	cfg := daemonFixture(t)
	release, answered := oldDaemon(t, cfg, "other bytes")
	defer func() { close(release); <-answered }()
	conn, err := net.Dial("unix", paths.DaemonSocket(cfg.Paths.Home))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	status, err := Status(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := requestStop(t.Context(), cfg, status, stopReplace); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST /mcp HTTP/1.1\r\nHost: localhost\r\nX-Late: 1\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("the late call was dropped: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || string(body) != "late call" || !response.Close {
		t.Fatalf("late call = HTTP %d %q close=%t err=%v, want it answered and the connection closed", response.StatusCode, body, response.Close, err)
	}
}
