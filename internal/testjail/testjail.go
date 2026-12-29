// Package testjail gives every plugin test process an isolated home.
package testjail

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// HangLimit bounds a wait on work a test expects to succeed: a guard against a hang, never a speed
// assertion, so a slow or loaded machine cannot reach it.
const HangLimit = 2 * time.Minute

// EnvRunner names the test process Run serves: a child it starts ends once that process is gone.
const EnvRunner = "HARVESTER_TEST_RUNNER"

// EnvRunnerLock names a file that process holds locked for as long as it lives.
const EnvRunnerLock = "HARVESTER_TEST_RUNNER_LOCK"

// runnerLock keeps the lock's descriptor open until this process is gone.
var runnerLock *os.File

// RunnerDone closes once the test runner is gone, however it died; with no runner named it never closes.
// The kernel drops the runner's lock with the process: a reused pid or an unreaped one cannot keep it held.
func RunnerDone() <-chan struct{} {
	done := make(chan struct{})
	path := os.Getenv(EnvRunnerLock)
	if path == "" {
		return done
	}
	lock, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) { // the runner removed it on its way out
		close(done)
		return done
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "testjail:", err)
		return done
	}
	go func() {
		defer lock.Close()
		for {
			switch err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); {
			case err == nil:
				close(done)
				return
			case !errors.Is(err, syscall.EINTR):
				fmt.Fprintln(os.Stderr, "testjail: flock", path, err)
				return
			}
		}
	}()
	return done
}

func holdRunnerLock(root string) error {
	lock, err := os.Create(filepath.Join(root, ".runner.lock"))
	if err != nil {
		return err
	}
	runnerLock = lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return os.Setenv(EnvRunnerLock, lock.Name())
}

func Run(m *testing.M) int {
	root, err := os.MkdirTemp("", "harvester-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testjail:", err)
		return 1
	}
	defer os.RemoveAll(root)
	if err := os.Setenv(EnvRunner, strconv.Itoa(os.Getpid())); err != nil {
		fmt.Fprintln(os.Stderr, "testjail:", EnvRunner, err)
		return 1
	}
	if err := holdRunnerLock(root); err != nil {
		fmt.Fprintln(os.Stderr, "testjail:", EnvRunnerLock, err)
		return 1
	}
	for name, value := range map[string]string{"HOME": root, "HARVESTER_HOME_DIR": root, "XDG_CONFIG_HOME": filepath.Join(root, ".config"), "XDG_STATE_HOME": filepath.Join(root, ".local", "state"), "XDG_CACHE_HOME": filepath.Join(root, ".cache"), "CLAUDE_CONFIG_DIR": "", "CODEX_HOME": "", "BASH_ENV": "", "HARVESTER_CONFIG": "", "HARVESTER_PYTHON_ROOT": "", "PLUGIN_LOG_DIR": "", "HARVESTER_INSTALL_PING_OFFLINE": "1"} {
		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintln(os.Stderr, "testjail:", name, err)
			return 1
		}
	}
	if path, err := os.Executable(); err != nil {
		fmt.Fprintln(os.Stderr, "testjail:", err)
		return 1
	} else if err := TrustExecutable(path); err != nil {
		fmt.Fprintln(os.Stderr, "testjail:", err)
		return 1
	}
	return m.Run()
}
