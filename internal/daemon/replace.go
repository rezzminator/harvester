package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/rezzminator/harvester/internal/config"
	"github.com/rezzminator/harvester/internal/paths"
)

// What Replace found or did.
const (
	ReplaceAbsent   = "absent"   // no daemon ran and none is wanted: nothing was started
	ReplaceStarted  = "started"  // no daemon ran and the external gateway wants one
	ReplaceCurrent  = "current"  // the running daemon is this very build: nothing was touched
	ReplaceReplaced = "replaced" // another build ran: this one took over from it
)

// Replacement is Replace's answer. Daemon is nil when none runs.
type Replacement struct {
	State           string      `json:"state"`
	PreviousVersion string      `json:"previous_version,omitempty"`
	Daemon          *StatusInfo `json:"daemon,omitempty"`
}

// executableDigest is the SHA-256 of the running binary's own bytes. On Linux /proc/self/exe reads the
// running inode even once its path holds another build; elsewhere the path is read, once, at first use.
var executableDigest = sync.OnceValues(func() (digest string, returnErr error) {
	path := "/proc/self/exe"
	if _, err := os.Stat(path); err != nil {
		if path, err = os.Executable(); err != nil {
			return "", fmt.Errorf("resolve harvester executable: %w", err)
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open harvester executable: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash harvester executable %s: %w", path, err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
})

// Replace makes the running daemon this very build, for an installer that has just put it in place. A
// daemon of another version, newer ones included, or of the same version with other bytes hands off to
// this executable: its admitted calls finish on it and new calls reach the successor. With no daemon
// running it starts none, unless external.enabled wants the gateway up.
func Replace(ctx context.Context, runtime config.Runtime) (Replacement, error) {
	binary, err := os.Executable()
	if err != nil {
		return Replacement{}, fmt.Errorf("resolve harvester executable: %w", err)
	}
	if binary, err = trustedExecutable(binary); err != nil {
		return Replacement{}, err
	}
	digest, err := executableDigest()
	if err != nil {
		return Replacement{}, err
	}
	return replace(ctx, runtime, binary, digest)
}

func replace(ctx context.Context, runtime config.Runtime, binary, digest string) (Replacement, error) {
	runtime, err := loadCurrent(runtime)
	if err != nil {
		return Replacement{}, err
	}
	if runtime.Version == "" {
		runtime.Version = "dev"
	}
	if err := privateRoot(runtime.Paths.Home); err != nil {
		return Replacement{}, err
	}
	bounded, cancel := context.WithTimeout(ctx, startupTimeout+drainTimeout)
	defer cancel()
	result := Replacement{State: ReplaceCurrent}
	started := false
	for {
		status, probeErr := Status(bounded, runtime)
		switch {
		case probeErr == nil && status.CleanupError != "":
			return result, fmt.Errorf("daemon unsafe cleanup; see %s: %s", paths.DaemonLog(runtime.Paths.Home), status.CleanupError)
		case probeErr == nil && status.ConfigPath != runtime.Config.Path:
			return result, fmt.Errorf("daemon configuration mismatch at %s: running %s requested %s", status.Endpoint, status.ConfigPath, runtime.Config.Path)
		case probeErr == nil && status.Draining:
			// Its socket goes, or its successor's appears.
		case probeErr == nil && status.Version == runtime.Version && status.ExecutableSHA256 == digest:
			result.Daemon = &status
			return result, nil
		case probeErr == nil:
			// Another build: the one found first, or one an older proxy started in the handoff's gap.
			if stopErr := requestStop(bounded, runtime, status, stopReplace); stopErr != nil {
				current, err := Status(bounded, runtime)
				if err == nil && sameInstance(current, status) && !current.Draining {
					return result, stopErr
				}
			}
			if result.State != ReplaceReplaced {
				result.State, result.PreviousVersion = ReplaceReplaced, status.Version
			}
			started = false
		case errors.Is(probeErr, ErrDaemonAbsent):
			if started {
				break
			}
			released, err := lockReleased(runtime)
			if err != nil {
				return result, err
			}
			if !released {
				break
			}
			if result.State != ReplaceReplaced {
				if !runtime.Config.Harvester.External.Enabled {
					return Replacement{State: ReplaceAbsent}, nil
				}
				result.State = ReplaceStarted
			}
			if err := startDetached(bounded, runtime, binary); err != nil {
				return result, fmt.Errorf("start harvester daemon; see %s: %w", paths.DaemonLog(runtime.Paths.Home), err)
			}
			started = true
		case errors.Is(probeErr, ErrDaemonUnresponsive) && result.State == ReplaceReplaced:
			// A probe that met the closing listener.
		default:
			return result, probeErr
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-bounded.Done():
			timer.Stop()
			return result, fmt.Errorf("wait for the replacing harvester daemon; see %s: %w", paths.DaemonLog(runtime.Paths.Home), bounded.Err())
		case <-timer.C:
		}
	}
}
