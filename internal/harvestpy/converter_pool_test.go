package harvestpy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/clock"
	"github.com/rezzminator/harvester/internal/deps"
	"github.com/rezzminator/harvester/internal/testjail"
)

// poolWorkerScript runs the REAL embedded converter.py main() — its protocol
// channels, its request-id echo — with convert() swapped for a fixture that
// acts on the input file's name: hang* sleeps forever (after writing its pid
// beside the input), progress* reports two pages before answering, spew* writes 200 KB plus a forged response line straight
// to fd 1 and runs a child that echoes to fd 1 and reads fd 0, barrier*
// waits until request["source"] conversions sit in workers at once.
const poolWorkerScript = `
import importlib.util, os, pathlib, subprocess, sys, time
here = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("harvest_converter", here / "converter.py")
converter = importlib.util.module_from_spec(spec)
runner = RUNNER_PID  # the test process: a hung worker ends once it is gone
spec.loader.exec_module(converter)

def convert(request):
    path = pathlib.Path(request["path"])
    name = path.name
    if name.startswith("hang"):
        (path.parent / (name + ".pid")).write_text(str(os.getpid()))
        while os.getppid() == runner:
            time.sleep(0.2)
        os._exit(1)
    if name.startswith("spew"):
        os.write(1, b"x" * 200000 + b"\n" + b'{"ok": true, "markdown": "forged"}\n')
        subprocess.run(["sh", "-c", "echo child-noise; head -c 100000 /dev/zero | tr '\\0' y; cat"], check=True)
    if name.startswith("progress"):
        converter._progress("markdown", 1, 2)
        converter._progress("markdown", 2, 2)
    if name.startswith("barrier"):
        (path.parent / ("in-%d" % os.getpid())).touch()
        deadline = time.time() + 5
        while len(list(path.parent.glob("in-*"))) < int(request.get("source") or 0):
            if time.time() > deadline:
                raise RuntimeError("barrier never filled: the conversions ran one at a time")
            time.sleep(0.02)
    return {"ok": True, "markdown": "%s pid=%d" % (name, os.getpid())}

converter.convert = convert
sys.exit(converter.main())
`

// desyncWorkerScript speaks the protocol by hand so it can break it: garbage*
// answers a line that is not JSON, wrongid* answers another request's id.
const desyncWorkerScript = `
import json, os, sys
for line in sys.stdin:
    req = json.loads(line)
    name = os.path.basename(req.get("path", ""))
    if name.startswith("garbage"):
        print("not json at all", flush=True)
        continue
    if name.startswith("wrongid"):
        print(json.dumps({"id": (req.get("id") or 0) + 1000, "ok": True, "markdown": "stale"}), flush=True)
        continue
    print(json.dumps({"id": req.get("id"), "ok": True, "markdown": "%s pid=%d" % (name, os.getpid())}), flush=True)
`

// poolRuntime writes script beside a copy of the embedded converter.py and
// answers the runtime that runs it under the host's python3 (a named skip
// without one).
func poolRuntime(t *testing.T, script string) Runtime {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("named gap: python3 is unavailable on this host; the converter pool tests did not run")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "converter.py"), ConverterSource(), 0o600); err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(dir, "pool_worker.py")
	if err := os.WriteFile(worker, []byte(strings.ReplaceAll(script, "RUNNER_PID", strconv.Itoa(os.Getpid()))), 0o600); err != nil {
		t.Fatal(err)
	}
	return Runtime{Python: python, Script: worker}
}

// poolConverter is a private-pool converter over runtime, closed at cleanup.
func poolConverter(t *testing.T, runtime Runtime) *Converter {
	t.Helper()
	converter := NewConverter(runtime)
	t.Cleanup(func() { _ = converter.Close() })
	return converter
}

// poolInput writes one fixture input named name into dir, its bytes naming
// it: a kill is remembered by the input's bytes, so two fixtures never share
// them.
func poolInput(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("<p>"+name+"</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// convertWithin runs one conversion under a test-level ceiling, so a
// regression that serializes or hangs fails on an assertion, never a timeout
// of the whole package.
func convertWithin(converter *Converter, ceiling time.Duration, request Request) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ceiling)
	defer cancel()
	return converter.Convert(ctx, request)
}

// waitForPid polls for the pid file a hang* conversion writes when it starts.
func waitForPid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(testjail.HangLimit)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path + ".pid"); err == nil && len(raw) > 0 {
			var pid int
			if _, err := fmt.Sscanf(string(raw), "%d", &pid); err == nil {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the conversion of %s never started", path)
	return 0
}

// processGone polls until pid no longer exists (killed and reaped).
func processGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// pidOf reads the worker pid a fixture conversion reports in its markdown.
func pidOf(t *testing.T, result Result) int {
	t.Helper()
	_, after, found := strings.Cut(result.Markdown, "pid=")
	var pid int
	if !found {
		t.Fatalf("markdown %q carries no pid", result.Markdown)
	}
	if _, err := fmt.Sscanf(after, "%d", &pid); err != nil {
		t.Fatalf("markdown %q: %v", result.Markdown, err)
	}
	return pid
}

// TestConverterPoolRunsConversionsInParallel is the incident's second half:
// one mutex around one worker serialized every conversion of every chat. Three
// conversions that each wait until all three sit in a worker at once can only
// finish on a pool of three.
func TestConverterPoolRunsConversionsInParallel(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 3
	converter := poolConverter(t, runtime)
	gate := t.TempDir()
	results := make([]Result, 3)
	errs := make([]error, 3)
	var wait sync.WaitGroup
	for index := range 3 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			input := poolInput(t, gate, fmt.Sprintf("barrier-%d.html", index))
			results[index], errs[index] = convertWithin(converter, testjail.HangLimit,
				Request{Path: input, Kind: "html", Source: "3"})
		}()
	}
	wait.Wait()
	pids := map[int]bool{}
	for index := range 3 {
		if errs[index] != nil {
			t.Fatalf("conversion %d: %v", index, errs[index])
		}
		pids[pidOf(t, results[index])] = true
	}
	if len(pids) != 3 {
		t.Fatalf("worker pids = %v, want three distinct workers", pids)
	}
}

// TestConverterPoolReplacesAHungWorker: one conversion hangs; the others
// complete on the rest of the pool, the hung one fails on its OWN deadline
// (the caller's context has a far later one) as ErrConverterTimeout, its
// process is killed, and the pool serves the next request.
func TestConverterPoolReplacesAHungWorker(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 3
	runtime.Timeout = 1500 * time.Millisecond
	converter := poolConverter(t, runtime)
	fake := clock.NewFake(time.Unix(0, 0))
	converter.pool.clock = fake
	dir := t.TempDir()
	hang := poolInput(t, dir, "hang.html")
	hung := make(chan error, 1)
	go func() {
		_, err := convertWithin(converter, testjail.HangLimit, Request{Path: hang, Kind: "html"})
		hung <- err
	}()
	hungPid := waitForPid(t, hang)
	errs := make([]error, 6)
	var wait sync.WaitGroup
	for index := range 6 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			input := poolInput(t, dir, fmt.Sprintf("page-%d.html", index))
			_, errs[index] = convertWithin(converter, testjail.HangLimit, Request{Path: input, Kind: "html"})
		}()
	}
	wait.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("conversion %d beside the hung one: %v", index, err)
		}
	}
	limit := time.After(testjail.HangLimit)
	for done := false; !done; {
		fake.Advance(runtime.Timeout)
		select {
		case err := <-hung:
			if !errors.Is(err, ErrConverterTimeout) {
				t.Fatalf("hung conversion error = %v, want ErrConverterTimeout", err)
			}
			done = true
		case <-limit:
			t.Fatal("the hung conversion never hit its own deadline")
		case <-time.After(time.Millisecond):
		}
	}
	if !processGone(hungPid, testjail.HangLimit) {
		t.Fatalf("the hung worker %d is still alive after its deadline", hungPid)
	}
	result, err := convertWithin(converter, testjail.HangLimit,
		Request{Path: poolInput(t, dir, "after.html"), Kind: "html"})
	if err != nil || pidOf(t, result) == hungPid {
		t.Fatalf("after the timeout: %+v, %v; want a conversion on a live worker", result, err)
	}
}

// TestConverterTakesProgressBeforeTheAnswer: the real converter.py main()
// writes each _progress report as its own line before the answer; the pool
// takes them in as progress and answers the conversion's markdown.
func TestConverterTakesProgressBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 1
	converter := poolConverter(t, runtime)
	result, err := convertWithin(converter, testjail.HangLimit,
		Request{Path: poolInput(t, t.TempDir(), "progress.html"), Kind: "html"})
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("progress.html pid=%d", pidOf(t, result)); result.Markdown != want {
		t.Fatalf("markdown = %q, want %q", result.Markdown, want)
	}
	converter.pool.mu.Lock()
	mark := *converter.pool.idle[0].mark.Load()
	converter.pool.mu.Unlock()
	if want := (conversionProgress{Stage: "markdown", Page: 2, Pages: 2}); !mark.reported || mark.progress != want {
		t.Fatalf("last progress = %+v (reported %t), want %+v", mark.progress, mark.reported, want)
	}
}

// TestConverterProtocolSurvivesNativeStdoutSpew: native code and children
// write straight to fd 1 and read fd 0. On the protocol pipe that output was
// read as the response (a desync) and, past 64 KiB, blocked the worker
// forever; a child reading fd 0 stole the next request. The worker answers
// its own response and then the next request, on the same process.
func TestConverterProtocolSurvivesNativeStdoutSpew(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 1
	converter := poolConverter(t, runtime)
	dir := t.TempDir()
	spew, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "spew.html"), Kind: "html"})
	if err != nil {
		t.Fatalf("spewing conversion: %v", err)
	}
	if !strings.HasPrefix(spew.Markdown, "spew.html pid=") {
		t.Fatalf("spewing conversion answered %q, want its own response", spew.Markdown)
	}
	next, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "next.html"), Kind: "html"})
	if err != nil {
		t.Fatalf("conversion after the spew: %v", err)
	}
	if !strings.HasPrefix(next.Markdown, "next.html pid=") || pidOf(t, next) != pidOf(t, spew) {
		t.Fatalf("after the spew: %q, want next.html on the same worker as %q", next.Markdown, spew.Markdown)
	}
}

// TestConverterCancelMidConversionKillsOnlyThatWorker: a conversion on the
// other worker completes while one hangs; cancelling the hung one's context
// (an MCP client cancel) returns context.Canceled at once and kills that
// worker only.
func TestConverterCancelMidConversionKillsOnlyThatWorker(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 2
	converter := poolConverter(t, runtime)
	dir := t.TempDir()
	hang := poolInput(t, dir, "hang.html")
	// The ceiling only bounds a regression that serializes the two: the
	// cancel below lands long before it.
	ctx, cancel := context.WithTimeout(context.Background(), testjail.HangLimit)
	defer cancel()
	hung := make(chan error, 1)
	go func() {
		_, err := converter.Convert(ctx, Request{Path: hang, Kind: "html"})
		hung <- err
	}()
	hungPid := waitForPid(t, hang)
	other, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "other.html"), Kind: "html"})
	if err != nil {
		t.Fatalf("conversion beside the hung one: %v", err)
	}
	cancel()
	select {
	case err := <-hung:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled conversion error = %v, want context.Canceled", err)
		}
	case <-time.After(testjail.HangLimit):
		t.Fatal("the cancelled conversion stayed blocked")
	}
	if !processGone(hungPid, testjail.HangLimit) {
		t.Fatalf("the cancelled worker %d is still alive", hungPid)
	}
	again, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "again.html"), Kind: "html"})
	if err != nil || pidOf(t, again) != pidOf(t, other) {
		t.Fatalf("after the cancel: %+v, %v; want the surviving worker %d", again, err, pidOf(t, other))
	}
}

// TestConverterQueueSaturationFailsFast: with every worker busy and the queue
// full, the next request fails at once with ErrConverterBusy instead of
// hanging behind them.
func TestConverterQueueSaturationFailsFast(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers, runtime.Queue = 1, 1
	converter := poolConverter(t, runtime)
	// The queue's wait never runs out: the queued request stays queued however slow the machine.
	converter.pool.clock = clock.NewFake(time.Unix(0, 0))
	dir := t.TempDir()
	hang := poolInput(t, dir, "hang.html")
	go func() { _, _ = convertWithin(converter, testjail.HangLimit, Request{Path: hang, Kind: "html"}) }()
	waitForPid(t, hang)
	go func() {
		_, _ = convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "queued.html"), Kind: "html"})
	}()
	deadline := time.Now().Add(testjail.HangLimit)
	for converter.pool.queued() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	_, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "rejected.html"), Kind: "html"})
	if !errors.Is(err, ErrConverterBusy) {
		t.Fatalf("saturated request error = %v, want ErrConverterBusy", err)
	}
}

// TestConverterDiscardsADesyncedWorker: a response line that is not JSON, or
// that answers another request's id, means the pipe can no longer be trusted:
// the request fails as ErrConverterDesync and that worker is killed, so the
// next request runs on a fresh process.
func TestConverterDiscardsADesyncedWorker(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, desyncWorkerScript)
	runtime.Workers = 1
	converter := poolConverter(t, runtime)
	dir := t.TempDir()
	first, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "one.html"), Kind: "html"})
	if err != nil {
		t.Fatal(err)
	}
	previous := pidOf(t, first)
	for _, broken := range []string{"garbage.html", "wrongid.html"} {
		_, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, broken), Kind: "html"})
		if !errors.Is(err, ErrConverterDesync) {
			t.Fatalf("%s: error = %v, want ErrConverterDesync", broken, err)
		}
		if !processGone(previous, testjail.HangLimit) {
			t.Fatalf("%s: the desynced worker %d is still alive", broken, previous)
		}
		next, err := convertWithin(
			converter,
			testjail.HangLimit,
			Request{Path: poolInput(t, dir, "next.html"), Kind: "html"},
		)
		if err != nil {
			t.Fatalf("after %s: %v", broken, err)
		}
		if pid := pidOf(t, next); pid == previous {
			t.Fatalf("after %s the request ran on the desynced worker %d", broken, pid)
		} else {
			previous = pid
		}
	}
}

// TestConverterReapsIdleWorkers: a worker idle past IdleTimeout is stopped
// (each one holds the docling models, about 2 GB), and the next request
// starts a fresh one.
func TestConverterReapsIdleWorkers(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 1
	runtime.IdleTimeout = 100 * time.Millisecond
	converter := poolConverter(t, runtime)
	dir := t.TempDir()
	first, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "one.html"), Kind: "html"})
	if err != nil {
		t.Fatal(err)
	}
	if !processGone(pidOf(t, first), testjail.HangLimit) {
		t.Fatalf("the idle worker %d was never reaped", pidOf(t, first))
	}
	second, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "two.html"), Kind: "html"})
	if err != nil || pidOf(t, second) == pidOf(t, first) {
		t.Fatalf("after the reap: %+v, %v; want a fresh worker", second, err)
	}
}

// TestSharedConverterSharesOnePool: the daemon's loopback and external
// harvester services hold one pool between them, so its worker bound is the
// process's; the workers outlive one holder's Close and stop at the last.
//
// Serial: it registers in the package-level sharedPools.
func TestSharedConverterSharesOnePool(t *testing.T) {
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers = 1
	first, second := SharedConverter(runtime), SharedConverter(runtime)
	t.Cleanup(func() { _ = first.Close(); _ = second.Close() })
	if first.pool != second.pool {
		t.Fatal("two shared converters over one runtime hold two pools")
	}
	dir := t.TempDir()
	before, err := convertWithin(first, testjail.HangLimit, Request{Path: poolInput(t, dir, "one.html"), Kind: "html"})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := convertWithin(second, testjail.HangLimit, Request{Path: poolInput(t, dir, "two.html"), Kind: "html"})
	if err != nil || pidOf(t, after) != pidOf(t, before) {
		t.Fatalf("after one holder closed: %+v, %v; want the same worker %d", after, err, pidOf(t, before))
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if !processGone(pidOf(t, before), testjail.HangLimit) {
		t.Fatalf("worker %d outlived the last holder", pidOf(t, before))
	}
	// A call still holding the closed converter (a gateway torn down by a
	// config reload mid-call) is refused rather than starting a worker in a
	// pool no Close will ever drain.
	if _, err := convertWithin(second, testjail.HangLimit,
		Request{Path: poolInput(t, dir, "late.html"), Kind: "html"}); !errors.Is(err, errConverterClosed) {
		t.Fatalf("conversion after the last Close: %v; want errConverterClosed", err)
	}
}

// TestConverterPoolSize is the default worker bound: a quarter of the CPUs,
// never more workers than a quarter of the memory holds at 2 GiB each, at
// least one, at most eight; with the memory unknown, at most two.
func TestConverterPoolSize(t *testing.T) {
	t.Parallel()
	const gib = uint64(1) << 30
	for _, test := range []struct {
		name   string
		cpus   int
		memory uint64
		want   int
	}{
		{"this workstation", 15, 62 * gib, 4},
		{"memory bound", 32, 16 * gib, 2},
		{"small box", 2, 4 * gib, 1},
		{"tiny memory still one", 8, 2 * gib, 1},
		{"huge box capped", 128, 1024 * gib, 8},
		{"memory unknown", 16, 0, 2},
		{"one cpu", 1, 64 * gib, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := converterPoolSize(test.cpus, test.memory); got != test.want {
				t.Fatalf("converterPoolSize(%d, %d GiB) = %d, want %d", test.cpus, test.memory/gib, got, test.want)
			}
		})
	}
}

// TestConversionDeadline: the stall window is the configured timeout (180 s
// by default), whatever the input's size; the ceiling is 30 minutes, or the
// window when that is longer.
func TestConversionDeadline(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                     string
		base, stall, wantCeiling time.Duration
	}{
		{"default window", 0, 180 * time.Second, 30 * time.Minute},
		{"configured window", 60 * time.Second, 60 * time.Second, 30 * time.Minute},
		{"a window past the ceiling is the ceiling", time.Hour, time.Hour, time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			stall := conversionStall(test.base)
			if ceiling := conversionCeiling(stall); stall != test.stall || ceiling != test.wantCeiling {
				t.Fatalf("conversionStall(%s), its ceiling = %s, %s; want %s, %s",
					test.base, stall, ceiling, test.stall, test.wantCeiling)
			}
		})
	}
}

// TestConverterQueuedCancelGivesBackItsPlace: a conversion cancelled while it
// waits for a worker (its MCP client disconnected) leaves the queue at once,
// so the next request queues in its place instead of being refused as busy.
func TestConverterQueuedCancelGivesBackItsPlace(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers, runtime.Queue = 1, 1
	converter := poolConverter(t, runtime)
	// The queue's wait never runs out: the queued request stays queued however slow the machine.
	converter.pool.clock = clock.NewFake(time.Unix(0, 0))
	dir := t.TempDir()
	hang := poolInput(t, dir, "hang.html")
	go func() { _, _ = convertWithin(converter, testjail.HangLimit, Request{Path: hang, Kind: "html"}) }()
	waitForPid(t, hang)
	queuedCtx, cancelQueued := context.WithCancel(context.Background())
	queued := make(chan error, 1)
	queuedInput := poolInput(t, dir, "queued.html")
	go func() {
		_, err := converter.Convert(queuedCtx, Request{Path: queuedInput, Kind: "html"})
		queued <- err
	}()
	deadline := time.Now().Add(testjail.HangLimit)
	for converter.pool.queued() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancelQueued()
	select {
	case err := <-queued:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled queued conversion: %v; want context.Canceled", err)
		}
	case <-time.After(testjail.HangLimit):
		t.Fatal("the cancelled conversion stayed queued")
	}
	next := poolInput(t, dir, "next.html")
	_, err := convertWithin(converter, 300*time.Millisecond, Request{Path: next, Kind: "html"})
	if errors.Is(err, ErrConverterBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("next request after the cancel: %v; want it queued until its own deadline", err)
	}
}

// gatedRunner holds every Start until release closes, so a test can Close
// the pool while a worker is starting (the docling import takes seconds).
type gatedRunner struct {
	deps.RealRunner
	starting chan struct{}
	release  chan struct{}
}

func (runner gatedRunner) Start(ctx context.Context, argv []string, options deps.StartOptions) (deps.Process, error) {
	runner.starting <- struct{}{}
	<-runner.release
	return runner.RealRunner.Start(ctx, argv, options)
}

// TestConverterCloseStopsAWorkerStillStarting: a Close (daemon shutdown, the
// last gateway's teardown) while a worker is starting stops that worker and
// fails its request, as it does a busy one, instead of the worker joining the
// drained pool and idling there for ten minutes with the models loaded.
func TestConverterCloseStopsAWorkerStillStarting(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runner := gatedRunner{starting: make(chan struct{}), release: make(chan struct{})}
	runtime.Runner, runtime.Workers = runner, 1
	converter := poolConverter(t, runtime)
	input := poolInput(t, t.TempDir(), "one.html")
	done := make(chan error, 1)
	go func() {
		_, err := convertWithin(converter, testjail.HangLimit, Request{Path: input, Kind: "html"})
		done <- err
	}()
	<-runner.starting
	if err := converter.Close(); err != nil {
		t.Fatal(err)
	}
	close(runner.release)
	if err := <-done; !errors.Is(err, errConverterClosed) {
		t.Fatalf("conversion whose worker started across Close: %v; want errConverterClosed", err)
	}
	converter.pool.mu.Lock()
	live, all, idle := converter.pool.live, len(converter.pool.all), len(converter.pool.idle)
	converter.pool.mu.Unlock()
	if live != 0 || all != 0 || idle != 0 {
		t.Fatalf("after Close: live=%d all=%d idle=%d; want no worker kept", live, all, idle)
	}
}

// TestConverterRetriesADeadReusedWorkerInItsOwnSlot: a request that drew an
// idle worker whose pipe broke (its process died while idle) retries on a
// fresh worker in the slot it already holds, never behind the queue: with the
// queue full it would otherwise be refused as busy for nothing it did.
func TestConverterRetriesADeadReusedWorkerInItsOwnSlot(t *testing.T) {
	t.Parallel()
	runtime := poolRuntime(t, poolWorkerScript)
	runtime.Workers, runtime.Queue = 1, 1
	converter := poolConverter(t, runtime)
	dir := t.TempDir()
	first, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "one.html"), Kind: "html"})
	if err != nil {
		t.Fatal(err)
	}
	converter.pool.mu.Lock()
	_ = converter.pool.idle[0].stdin.Close() // the idle worker's pipe is gone
	// Two conversions arrived meanwhile: the queue is full.
	converter.pool.waiters = append(converter.pool.waiters, make(chan poolGrant, 1), make(chan poolGrant, 1))
	converter.pool.mu.Unlock()
	second, err := convertWithin(converter, testjail.HangLimit, Request{Path: poolInput(t, dir, "two.html"), Kind: "html"})
	if err != nil || pidOf(t, second) == pidOf(t, first) {
		t.Fatalf("request on the dead reused worker: %+v, %v; want a fresh worker in its slot", second, err)
	}
}

// scriptedRunner starts scriptedWorkers in place of converter processes, so a
// test speaks the worker's side of the protocol line by line while the pool
// runs on a fake clock.
type scriptedRunner struct {
	mu      sync.Mutex
	starts  int
	workers chan *scriptedWorker
}

func newScriptedRunner() *scriptedRunner {
	return &scriptedRunner{workers: make(chan *scriptedWorker, 8)}
}

func (runner *scriptedRunner) Run(context.Context, []string, deps.RunOptions) (deps.RunResult, error) {
	return deps.RunResult{}, errors.New("scripted runner only starts converter workers")
}

func (runner *scriptedRunner) LookPath(name string) (string, error) { return name, nil }

func (runner *scriptedRunner) Start(context.Context, []string, deps.StartOptions) (deps.Process, error) {
	stdinReader, stdinWriter := io.Pipe()
	stdoutReader, stdoutWriter := io.Pipe()
	worker := &scriptedWorker{
		stdinReader: stdinReader, stdinWriter: stdinWriter, requests: bufio.NewReader(stdinReader),
		stdoutReader: stdoutReader, stdoutWriter: stdoutWriter, killed: make(chan struct{}),
	}
	runner.mu.Lock()
	runner.starts++
	runner.mu.Unlock()
	runner.workers <- worker
	return worker, nil
}

func (runner *scriptedRunner) started() int {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	return runner.starts
}

// next is the worker the pool started for the conversion under test.
func (runner *scriptedRunner) next(t *testing.T) *scriptedWorker {
	t.Helper()
	select {
	case worker := <-runner.workers:
		return worker
	case <-time.After(testjail.HangLimit):
		t.Fatal("the pool never started a worker")
		return nil
	}
}

// scriptedWorker is one fake converter process: the test reads its request
// lines and writes its response lines; a kill closes both pipes.
type scriptedWorker struct {
	stdinReader  *io.PipeReader
	stdinWriter  *io.PipeWriter
	requests     *bufio.Reader
	stdoutReader *io.PipeReader
	stdoutWriter *io.PipeWriter
	killOnce     sync.Once
	killed       chan struct{}
}

func (worker *scriptedWorker) Pid() int                           { return 4242 }
func (worker *scriptedWorker) StdinPipe() (io.WriteCloser, error) { return worker.stdinWriter, nil }
func (worker *scriptedWorker) StdoutPipe() (io.ReadCloser, error) { return worker.stdoutReader, nil }
func (worker *scriptedWorker) KillGroup() error                   { return worker.Kill() }
func (worker *scriptedWorker) Wait() error                        { <-worker.killed; return nil }
func (worker *scriptedWorker) Kill() error {
	worker.killOnce.Do(func() {
		_ = worker.stdinReader.Close()
		_ = worker.stdoutWriter.Close()
		close(worker.killed)
	})
	return nil
}

// request reads the one request line the pool wrote and answers its id.
func (worker *scriptedWorker) request(t *testing.T) uint64 {
	t.Helper()
	line, err := worker.requests.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the request line: %v", err)
	}
	var request struct {
		ID uint64 `json:"id"`
	}
	if err := json.Unmarshal(line, &request); err != nil {
		t.Fatalf("request line %q: %v", line, err)
	}
	return request.ID
}

// say writes one response line; a write to a killed worker is ignored.
func (worker *scriptedWorker) say(line string) {
	_, _ = worker.stdoutWriter.Write([]byte(line + "\n"))
}

// scriptedConverter is a private-pool converter over a scriptedRunner on a
// fake clock, its stall window the default 180 s.
func scriptedConverter(t *testing.T) (*Converter, *scriptedRunner, *clock.Fake) {
	t.Helper()
	runner := newScriptedRunner()
	script := filepath.Join(t.TempDir(), "converter.py")
	if err := os.WriteFile(script, []byte("# scripted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	converter := poolConverter(t, Runtime{Python: "python3", Script: script, Runner: runner, Workers: 1})
	fake := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	converter.pool.clock = fake
	return converter, runner, fake
}

// startConversion runs one conversion in the background, its result on the
// channel; the caller's context only bounds a regression that hangs.
func startConversion(converter *Converter, request Request) <-chan error {
	result := make(chan error, 1)
	go func() {
		_, err := convertWithin(converter, testjail.HangLimit, request)
		result <- err
	}()
	return result
}

// conversionResult waits for the background conversion's error.
func conversionResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(testjail.HangLimit):
		t.Fatal("the conversion never answered")
		return nil
	}
}

// waitForProgress polls until the pool has taken in progress line page.
func waitForProgress(t *testing.T, converter *Converter, page int) {
	t.Helper()
	deadline := time.Now().Add(testjail.HangLimit)
	for time.Now().Before(deadline) {
		converter.pool.mu.Lock()
		for worker := range converter.pool.all {
			if mark := worker.mark.Load(); mark != nil && mark.reported && mark.progress.Page == page {
				converter.pool.mu.Unlock()
				return
			}
		}
		converter.pool.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the pool never took in progress page %d", page)
}

// TestConverterDeadlineFollowsProgress: a worker is judged by its progress,
// not its input's size: each progress line renews the 180 s stall window, an
// OCR allowance widens the next one, silence kills exactly at the window, the
// size-scaled first deadline holds however early progress comes, and the
// 30-minute ceiling kills a worker that is still progressing.
func TestConverterDeadlineFollowsProgress(t *testing.T) {
	t.Parallel()
	const killed = "harvestpy conversion exceeded its deadline: "
	for _, test := range []struct {
		name    string
		sizeMiB int64           // the input's size; 0 is the small fixture
		reports []time.Duration // the gap before each progress line
		allowS  float64         // every progress line's allowance; -1 is 120 on the first line only
		silence time.Duration   // after the last line
		body    string          // every progress line's body; "" is an ocr page object
		answer  bool
		want    string // "" is the answer delivered
	}{
		{"progress keeps the worker alive past the window", 0, []time.Duration{100 * time.Second}, 0, 179 * time.Second, "", true, ""},
		{"silence one step before the window is alive", 0, nil, 0, 180*time.Second - time.Nanosecond, "", true, ""},
		{"silence kills exactly at the window", 0, nil, 0, 180 * time.Second, "", false,
			killed + "stalled: no progress within 3m0s (no progress reported); the worker was killed and is replaced"},
		{"an OCR allowance widens the next wait", 0, []time.Duration{10 * time.Second}, 120, 300*time.Second - time.Nanosecond, "", true, ""},
		{"an allowance past the ceiling waits until the ceiling", 0, []time.Duration{10 * time.Second}, 1e300, 30*time.Minute - 10*time.Second - time.Nanosecond, "", true, ""},
		{"silence past the widened wait kills", 0, []time.Duration{10 * time.Second}, 120, 300 * time.Second, "", false,
			killed + "stalled: no progress within 5m0s (last progress: ocr page 1 of 280); the worker was killed and is replaced"},
		{"the ceiling kills a still-progressing worker", 0, []time.Duration{170 * time.Second, 170 * time.Second, 170 * time.Second, 170 * time.Second, 170 * time.Second,
			170 * time.Second, 170 * time.Second, 170 * time.Second, 170 * time.Second, 170 * time.Second},
			0, 170 * time.Second, "", false,
			killed + "still running at its 30m0s ceiling (last progress: ocr page 10 of 280); the worker was killed and is replaced"},
		{"a 10 MiB input without progress is alive one step before its size-scaled budget",
			10, nil, 0, 330*time.Second - time.Nanosecond, "", true, ""},
		{"a 10 MiB input without progress is killed at its size-scaled budget",
			10, nil, 0, 330 * time.Second, "", false,
			killed + "stalled: no progress within 5m30s (no progress reported); the worker was killed and is replaced"},
		{"a small input without progress is killed at the stall window",
			0, nil, 0, 180 * time.Second, "", false,
			killed + "stalled: no progress within 3m0s (no progress reported); the worker was killed and is replaced"},
		{"a 10 MiB input with early progress is alive one step before its size-scaled budget",
			10, []time.Duration{100 * time.Second}, 0, 230*time.Second - time.Nanosecond, "", true, ""},
		{"a 10 MiB input with early progress is killed at its size-scaled budget",
			10, []time.Duration{100 * time.Second}, 0, 230 * time.Second, "", false,
			killed + "stalled: no progress within 3m50s (last progress: ocr page 1 of 280); the worker was killed and is replaced"},
		{"a 10 MiB input is killed one stall window after progress past its budget",
			10, []time.Duration{200 * time.Second}, 0, 180 * time.Second, "", false,
			killed + "stalled: no progress within 3m0s (last progress: ocr page 1 of 280); the worker was killed and is replaced"},
		{"a 10 MiB input is alive one step before the stall window after progress past its budget",
			10, []time.Duration{200 * time.Second}, 0, 180*time.Second - time.Nanosecond, "", true, ""},
		{"a line ending an OCR allowance brings the kill back to one stall window",
			0, []time.Duration{170 * time.Second, 20 * time.Second}, -1, 180 * time.Second, "", false,
			killed + "stalled: no progress within 3m0s (last progress: ocr page 2 of 280); the worker was killed and is replaced"},
		{"a progress line that is not an object still keeps the worker alive",
			0, []time.Duration{100 * time.Second}, 0, 179 * time.Second, `"page one"`, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			converter, runner, fake := scriptedConverter(t)
			input := poolInput(t, t.TempDir(), "paper.pdf")
			if test.sizeMiB > 0 {
				if err := os.Truncate(input, test.sizeMiB<<20); err != nil {
					t.Fatal(err)
				}
			}
			result := startConversion(converter, Request{Path: input, Kind: "pdf"})
			worker := runner.next(t)
			id := worker.request(t)
			for index, gap := range test.reports {
				fake.Advance(gap)
				allowS := test.allowS
				if allowS < 0 {
					allowS = 0
					if index == 0 {
						allowS = 120
					}
				}
				body, page := fmt.Sprintf(`{"stage":"ocr","page":%d,"pages":280,"allow_s":%g}`, index+1, allowS), index+1
				if test.body != "" {
					body, page = test.body, 0
				}
				worker.say(fmt.Sprintf(`{"id":%d,"progress":%s}`, id, body))
				waitForProgress(t, converter, page)
			}
			fake.Advance(test.silence)
			if test.answer {
				worker.say(fmt.Sprintf(`{"id":%d,"ok":true,"markdown":"converted"}`, id))
			}
			got := ""
			if err := conversionResult(t, result); err != nil {
				got = err.Error()
				if !errors.Is(err, ErrConverterTimeout) {
					t.Fatalf("error %q is not ErrConverterTimeout", got)
				}
			}
			if got != test.want {
				t.Fatalf("conversion error\n got: %q\nwant: %q", got, test.want)
			}
		})
	}
}

// TestConverterRemembersAKilledDocument: a document killed at its deadline is
// answered from memory, without a worker, for an hour after its kill; other
// bytes, other options, another harvester version or an expired hour convert
// afresh.
func TestConverterRemembersAKilledDocument(t *testing.T) {
	t.Parallel()
	const kill = "harvestpy conversion exceeded its deadline: stalled: no progress within 3m0s (no progress reported); " +
		"the worker was killed and is replaced"
	for _, test := range []struct {
		name   string
		later  time.Duration
		change func(converter *Converter, request *Request)
		want   string // "" is a fresh conversion on a new worker
	}{
		{"the same document within the hour", 59 * time.Minute, nil,
			kill + " (killed at 2026-01-01T00:03:00Z, 59m0s ago; not run again: the same document with the same options " +
				"is answered from memory for 1h0m0s after its kill)"},
		{"one step before the hour", time.Hour - time.Nanosecond, nil,
			kill + " (killed at 2026-01-01T00:03:00Z, 1h0m0s ago; not run again: the same document with the same options " +
				"is answered from memory for 1h0m0s after its kill)"},
		{"at the hour", time.Hour, nil, ""},
		{"OCR asked", time.Minute, func(_ *Converter, request *Request) { request.OCR = true }, ""},
		{"another OCR language", time.Minute, func(_ *Converter, request *Request) { request.OCRLang = "ja" }, ""},
		{"another harvester version", time.Minute, func(converter *Converter, _ *Request) {
			converter.pool.version = "0.0.0-other"
		}, ""},
		{"other bytes", time.Minute, func(_ *Converter, request *Request) {
			if err := os.WriteFile(request.Path, []byte("%PDF other"), 0o600); err != nil {
				panic(err)
			}
		}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			converter, runner, fake := scriptedConverter(t)
			request := Request{Path: poolInput(t, t.TempDir(), "scan.pdf"), Kind: "pdf"}
			result := startConversion(converter, request)
			runner.next(t).request(t)
			fake.Advance(180 * time.Second)
			if err := conversionResult(t, result); err == nil || err.Error() != kill {
				t.Fatalf("first conversion error = %v, want %q", err, kill)
			}
			fake.Advance(test.later)
			if test.change != nil {
				test.change(converter, &request)
			}
			result = startConversion(converter, request)
			if test.want != "" {
				err := conversionResult(t, result)
				if err == nil || err.Error() != test.want || !errors.Is(err, ErrConverterTimeout) {
					t.Fatalf("remembered conversion error\n got: %v\nwant: %q", err, test.want)
				}
				if starts := runner.started(); starts != 1 {
					t.Fatalf("workers started = %d, want 1: a remembered kill starts none", starts)
				}
				return
			}
			worker := runner.next(t)
			worker.say(fmt.Sprintf(`{"id":%d,"ok":true,"markdown":"converted"}`, worker.request(t)))
			if err := conversionResult(t, result); err != nil {
				t.Fatalf("fresh conversion: %v", err)
			}
			if starts := runner.started(); starts != 2 {
				t.Fatalf("workers started = %d, want 2", starts)
			}
		})
	}
}
