package obs

import (
	"testing"
)

// exitStatus is a wait error naming its exit code, as exec.ExitError does: -1
// for a child a signal ended.
type exitStatus int

func (status exitStatus) Error() string { return "exit status" }
func (status exitStatus) ExitCode() int { return int(status) }

// TestProcessExitLevel: a sidecar's exit is INFO only when harvester stopped it
// and a signal ended it; a worker that exited on its own with a code is WARN,
// stopped afterwards or not.
func TestProcessExitLevel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped bool
		code    int
		want    string
	}{
		{"harvester's own kill", true, -1, "INFO"},
		{"a worker that exited with a code before harvester stopped it", true, 3, "WARN"},
		{"a worker that exited with a code", false, 3, "WARN"},
		{"a worker a signal ended unasked", false, -1, "WARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, recorder := Test(t)
			process := NewProcess(ctx, "converter")
			process.Started(4242, nil)
			if tc.stopped {
				process.Stop("close")
			}
			process.Exited(exitStatus(tc.code))
			var levels []string
			for _, record := range recorder.Records() {
				if op, _ := record.Field("op"); op == "exit" {
					levels = append(levels, record.Level)
				}
			}
			if len(levels) != 1 || levels[0] != tc.want {
				t.Fatalf("exit records' levels = %v, want [%s]\n%s", levels, tc.want, recorder.Raw())
			}
		})
	}
}
