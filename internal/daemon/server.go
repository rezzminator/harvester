package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rezzminator/harvester/internal/config"
	"github.com/rezzminator/harvester/internal/deps"
	"github.com/rezzminator/harvester/internal/harvestmcp"
	"github.com/rezzminator/harvester/internal/obs"
	"github.com/rezzminator/harvester/internal/paths"
)

func runtimeForService(cfg config.Runtime) harvestmcp.Runtime {
	runtime := harvestmcp.RuntimeFromConfig(cfg.Paths.Home, cfg.Config.Harvester)
	runtime.Machine = &cfg.Config
	runtime.RequireAbsoluteFiles = true
	// Identical runner identity lets both security views hold the same converter pool.
	runtime.Runner = obs.Runner(deps.RealRunner{})
	return runtime
}

func NewGateway(cfg config.Runtime) (*harvestmcp.RemoteServer, *http.Server, error) {
	return newGateway(cfg, runtimeForService(cfg))
}

func newGateway(cfg config.Runtime, runtime harvestmcp.Runtime) (*harvestmcp.RemoteServer, *http.Server, error) {
	settings := cfg.Config.Harvester.External
	if !settings.Enabled {
		return nil, nil, errors.New("external.enabled is false")
	}
	statePath := ""
	if settings.StateDir != "" {
		statePath = filepath.Join(settings.StateDir, "auth.json")
	}
	remote, err := harvestmcp.NewRemote(harvestmcp.RemoteOptions{Runtime: runtime, Version: cfg.Version, PublicURL: settings.PublicURL, Passphrase: settings.Passphrase, StaticToken: settings.StaticToken, StatePath: statePath})
	if err != nil {
		return nil, nil, fmt.Errorf("configure external gateway: %w", err)
	}
	server := &http.Server{Addr: net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port)), Handler: remote.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute}
	return remote, server, nil
}

type admission struct {
	sync.Mutex
	draining bool
	// handingOff: a successor takes the endpoint; until draining the local calls
	// already on their way here are still admitted.
	handingOff bool
	serving    int // admitted calls still being answered
	active     sync.WaitGroup
}

func (g *admission) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.Lock()
		if g.draining {
			g.Unlock()
			http.Error(w, "harvester daemon is draining", http.StatusServiceUnavailable)
			return
		}
		if g.handingOff {
			w.Header().Set("Connection", "close") // the client's next call dials the successor
		}
		g.active.Add(1)
		g.serving++
		g.Unlock()
		defer g.active.Done()
		defer func() {
			g.Lock()
			g.serving--
			g.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

// gatewayHandler is handler refusing from the handoff on: the successor owns the credential state.
func (g *admission) gatewayHandler(next http.Handler) http.Handler {
	admitted := g.handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.Lock()
		handingOff := g.handingOff
		g.Unlock()
		if handingOff {
			http.Error(w, "harvester daemon is draining", http.StatusServiceUnavailable)
			return
		}
		admitted.ServeHTTP(w, r)
	})
}

func (g *admission) drain() { g.Lock(); g.draining = true; g.Unlock() }

func (g *admission) wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { g.active.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("daemon drain did not finish active work: %w", ctx.Err())
	}
}

func acquire(runtime config.Runtime) (*os.File, bool, error) {
	if err := privateRoot(runtime.Paths.Home); err != nil {
		return nil, false, err
	}
	path := paths.DaemonLock(runtime.Paths.Home)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open daemon lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	if err := checkPrivate(path, 0); err != nil {
		file.Close()
		return nil, false, err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lock daemon: %w", err)
	}
	return file, true, nil
}

// checkSocketPath refuses a socket path the kernel cannot bind (sun_path holds 104 bytes on macOS,
// 108 on Linux, its NUL included) by name, where bind alone says only "invalid argument".
func checkSocketPath(socket string) error {
	if limit := len(syscall.RawSockaddrUnix{}.Path); len(socket) >= limit {
		return fmt.Errorf("daemon socket path %s is %d bytes, over the %d-byte unix socket path limit; set XDG_STATE_HOME to a shorter directory", socket, len(socket), limit-1)
	}
	return nil
}

func Serve(ctx context.Context, runtime config.Runtime) error {
	return serve(ctx, runtime, drainTimeout, handoffTimeout, nil)
}

// successorWaiting runs after a successor probed a healthy draining daemon; a test observes it.
var successorWaiting = func() {}

// serve runs the daemon until ctx ends or a /stop asks it to. A stop in mode shutdown (harvester stop)
// drains admitted calls for drainWindow while keeping the socket and the lock. Any other stop is a
// replacement's handoff: the socket and the lock pass to the successor at once, and the admitted calls
// finish here within handoffWindow, so a replacement cuts no call that ends within its own limits.
func serve(ctx context.Context, runtime config.Runtime, drainWindow, handoffWindow time.Duration, admittedHandler http.Handler) (returnErr error) {
	if runtime.Version == "" {
		runtime.Version = "dev"
	}
	// Hashed before the lock and the socket: a published socket answers at once.
	executableSHA256, err := executableDigest()
	if err != nil {
		// Replace then takes this daemon for another build.
		obs.Logger(ctx).Warn("harvester daemon cannot hash its executable", obs.FieldErr, err.Error())
	}
	lock, held, err := acquire(runtime)
	if err != nil {
		return err
	}
	if !held {
		bounded, cancel := context.WithTimeout(ctx, startupTimeout)
		defer cancel()
		for {
			status, err := Status(bounded, runtime)
			if err == nil && status.CleanupError != "" {
				return fmt.Errorf("daemon unsafe cleanup; see %s: %s", paths.DaemonLog(runtime.Paths.Home), status.CleanupError)
			}
			if err == nil && !status.Draining {
				if status.ConfigPath != runtime.Config.Path || status.Stale || status.Version != runtime.Version {
					return fmt.Errorf("existing daemon configuration/version differs; run harvester setup to refresh it")
				}
				return nil
			}
			if err != nil && !errors.Is(err, ErrDaemonAbsent) {
				return fmt.Errorf("daemon lock held but health failed: %w", err)
			}
			lock, held, err = acquire(runtime)
			if err != nil {
				return err
			}
			if held {
				break
			}
			if err == nil {
				successorWaiting()
			}
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-bounded.Done():
				timer.Stop()
				return fmt.Errorf("daemon lock held without healthy daemon; see %s: %w", paths.DaemonLog(runtime.Paths.Home), bounded.Err())
			case <-timer.C:
			}
		}
	}
	releaseLock := sync.OnceValue(lock.Close)
	defer func() { returnErr = errors.Join(returnErr, releaseLock()) }()
	socket := paths.DaemonSocket(runtime.Paths.Home)
	if err := checkPrivate(socket, os.ModeSocket); err == nil {
		if err := os.Remove(socket); err != nil {
			return fmt.Errorf("remove stale daemon socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkSocketPath(socket); err != nil {
		return err
	}
	// The socket appears at its path already private: bound under another name, made 0600, then renamed
	// in. A proxy probing while this daemon starts reads it absent, never as an unsafe socket.
	bind := paths.DaemonSocketBind(runtime.Paths.Home)
	if err := os.Remove(bind); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove leftover daemon socket bind: %w", err)
	}
	listener, err := net.Listen("unix", bind)
	if err != nil {
		return fmt.Errorf("listen daemon socket: %w", err)
	}
	unixListener := listener.(*net.UnixListener)
	unixListener.SetUnlinkOnClose(false)
	defer func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			returnErr = errors.Join(returnErr, err)
		}
	}()
	if err := os.Chmod(bind, 0o600); err != nil {
		return errors.Join(fmt.Errorf("protect daemon socket: %w", err), os.Remove(bind))
	}
	if err := os.Rename(bind, socket); err != nil {
		return errors.Join(fmt.Errorf("publish daemon socket: %w", err), os.Remove(bind))
	}
	socketInfo, err := os.Lstat(socket)
	if err != nil {
		return err
	}
	// removeSocket leaves a successor's socket at the same path in place.
	removeSocket := sync.OnceValue(func() error {
		current, err := os.Lstat(socket)
		if err == nil && os.SameFile(socketInfo, current) {
			return os.Remove(socket)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
	defer func() { returnErr = errors.Join(returnErr, removeSocket()) }()
	// The digest is read before the service's runtime, so a search backend that
	// turns ready in between leaves a stale digest, which a proxy replaces.
	digest, err := identity(runtime)
	if err != nil {
		return err
	}
	runtimeService := runtimeForService(runtime)
	service, err := harvestmcp.NewConfiguredHarvester(runtime.Version, runtimeService)
	if err != nil {
		return fmt.Errorf("configure local MCP service: %w", err)
	}
	resources := []func() error{service.Close}
	var resourceOnce sync.Once
	var resourceErr error
	closeResources := func() error {
		resourceOnce.Do(func() {
			for _, closeResource := range resources {
				resourceErr = errors.Join(resourceErr, closeResource())
			}
		})
		return resourceErr
	}
	defer func() { returnErr = errors.Join(returnErr, closeResources()) }()
	gate := &admission{}
	stop := make(chan struct{})
	var stopOnce sync.Once
	requestDrain := func() { gate.drain(); stopOnce.Do(func() { close(stop) }) }
	searchCtx, stopSearch := context.WithCancel(ctx)
	searchDone := make(chan struct{})
	go func() {
		defer close(searchDone)
		bootSearch(searchCtx, runtime)
	}()
	defer func() {
		stopSearch()
		<-searchDone
	}()
	// stale is the one judgement of this daemon's identity: the configuration on disk, read in this
	// daemon's own environment. A client's digest, encoded by its build in its environment, made two
	// clients differing in either replace each other's daemon without end.
	// staleFailing holds a failing streak of the check, so every /healthz probe of it logs one row, not one each.
	var staleFailing atomic.Bool
	stale := func(ctx context.Context) bool {
		current, err := loadCurrent(runtime)
		if err != nil {
			if !staleFailing.Swap(true) {
				obs.Logger(ctx).Warn("harvester daemon cannot reload its configuration; it reports itself stale", obs.FieldErr, err.Error(), "path", runtime.Config.Path)
			}
			return true
		}
		latest, err := identity(current)
		if err != nil {
			if !staleFailing.Swap(true) {
				obs.Logger(ctx).Warn("harvester daemon cannot compute its identity; it reports itself stale", obs.FieldErr, err.Error())
			}
			return true
		}
		staleFailing.Store(false)
		return latest != digest
	}
	status := StatusInfo{Service: serviceMarker, PID: os.Getpid(), Version: runtime.Version, Started: time.Now().UTC(), Endpoint: socket, Gateway: runtime.Config.Harvester.External.Enabled, ConfigPath: runtime.Config.Path, ConfigDigest: digest, ExecutableSHA256: executableSHA256}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		isStale := stale(r.Context())
		gate.Lock()
		snapshot := status
		snapshot.Stale = isStale
		snapshot.UptimeSeconds = time.Since(status.Started).Seconds()
		snapshot.Draining = gate.draining || gate.handingOff
		gate.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
			obs.Logger(r.Context()).Warn("write daemon health", obs.FieldErr, err.Error())
		}
	})
	mux.HandleFunc("/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var expected StatusInfo
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&expected); err != nil {
			http.Error(w, "expected daemon instance required", http.StatusBadRequest)
			return
		}
		mode := r.URL.Query().Get("mode")
		if mode != stopShutdown && mode != stopReplace && !stale(r.Context()) {
			http.Error(w, "daemon is current: a handoff asked on the client's own digest is refused", http.StatusConflict)
			return
		}
		gate.Lock()
		if !sameInstance(expected, status) {
			gate.Unlock()
			http.Error(w, "daemon instance changed before drain", http.StatusConflict)
			return
		}
		if mode != stopShutdown && !gate.draining {
			gate.handingOff = true
		} else if !gate.handingOff {
			gate.draining = true
		}
		gate.Unlock()
		stopOnce.Do(func() { close(stop) })
		w.WriteHeader(http.StatusAccepted)
	})
	var mcpHandler http.Handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return service.Server() }, &mcp.StreamableHTTPOptions{JSONResponse: true, Stateless: false, DisableLocalhostProtection: false})
	if admittedHandler != nil {
		mcpHandler = admittedHandler
	}
	mux.Handle("/mcp", gate.handler(harvestmcp.LinkClientDisconnect(mcpHandler)))
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	baseContext := func(net.Listener) context.Context { return requests }
	local := &http.Server{Handler: mux, BaseContext: baseContext, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	servers := []*http.Server{local}
	listeners := []net.Listener{listener}
	var gateway *harvestmcp.RemoteServer
	if status.Gateway {
		remote, server, err := newGateway(runtime, runtimeService)
		if err != nil {
			return err
		}
		gateway = remote
		resources = append(resources, remote.Close)
		external, err := net.Listen("tcp", server.Addr)
		if err != nil {
			// Daemons of two state folders each hold their own lock and share this port: the loser of that
			// start leaves quietly when a healthy harvester gateway holds it.
			if errors.Is(err, syscall.EADDRINUSE) {
				bounded, cancel := context.WithTimeout(ctx, probeTimeout)
				holderErr := remote.HeldBy(bounded, server.Addr)
				cancel()
				if holderErr == nil {
					obs.Logger(ctx).Info("harvester daemon leaves: a healthy harvester gateway already holds its port", "addr", server.Addr)
					return nil
				}
				// The holder may have left between the bind and the probe (a handoff closes its listeners first).
				if again, retryErr := net.Listen("tcp", server.Addr); retryErr == nil {
					external, err = again, nil
				} else {
					err = errors.Join(err, holderErr)
				}
			}
		}
		if err != nil {
			return fmt.Errorf("listen external gateway %s: %w", server.Addr, err)
		}
		server.BaseContext = baseContext
		server.Handler = gate.gatewayHandler(server.Handler)
		servers = append(servers, server)
		listeners = append(listeners, external)
	}
	done := make(chan error, len(servers))
	for index, server := range servers {
		go func(server *http.Server, listener net.Listener) { done <- server.Serve(listener) }(server, listeners[index])
	}
	// A gateway daemon is still reached by its remote clients without the local socket.
	var lost <-chan string
	if !status.Gateway {
		watching, stopWatching := context.WithCancel(ctx)
		defer stopWatching()
		lost = watchEndpoint(watching, gate, socket, socketInfo)
	}
	var serveErr error
	handingOff := false
	select {
	case <-ctx.Done():
	case <-stop:
		gate.Lock()
		handingOff = gate.handingOff
		gate.Unlock()
	case serveErr = <-done:
	case reason := <-lost:
		// A row in a level file would recreate a deleted state folder: with it and the log folder gone, stderr only.
		_, stateErr := os.Lstat(paths.StateRoot(runtime.Paths.Home))
		_, logErr := os.Lstat(paths.LogDir(runtime.Paths.Home))
		if errors.Is(stateErr, os.ErrNotExist) && errors.Is(logErr, os.ErrNotExist) {
			obs.DropFiles()
		}
		obs.Logger(ctx).Warn("harvester daemon ends: no client can reach it, " + reason)
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	window := drainWindow
	if handingOff {
		window = handoffWindow
		// Give the endpoint up: the gateway's port, the socket's path and the lock, so the successor takes
		// over at once. The successor loads the gateway's credential state when it takes the lock: no write
		// of this daemon's may land after that, or one would erase the other's clients and refresh tokens.
		for _, listener := range listeners[1:] {
			if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				serveErr = errors.Join(serveErr, fmt.Errorf("close daemon listener for handoff: %w", err))
			}
		}
		gateway.HandOff()
		serveErr = errors.Join(serveErr, removeSocket(), releaseLock())
		obs.Logger(ctx).Info("harvester daemon handed off to its successor; finishing admitted calls", "window", window.String())
		// The unlinked socket still answers what was already sent or dialled to it: refusing those calls
		// failed every one that met the handoff.
		arriving := time.NewTimer(min(handoffGrace, window))
		select {
		case <-ctx.Done():
		case <-arriving.C:
		}
		arriving.Stop()
	}
	requestDrain()
	if handingOff {
		// Stop accepting; the admitted calls finish on their open connections, each closed once it answers.
		for _, server := range servers {
			server.SetKeepAlivesEnabled(false)
		}
		for _, listener := range listeners {
			if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				serveErr = errors.Join(serveErr, fmt.Errorf("close daemon listener for handoff: %w", err))
			}
		}
		for range servers {
			if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
				serveErr = errors.Join(serveErr, err)
			}
		}
	}
	markUnsafe := func(cleanupErr error) {
		ownership := "retaining daemon ownership"
		if handingOff {
			ownership = "the successor already owns the daemon"
		}
		unsafe := fmt.Errorf("unsafe cleanup: owned work remains after cancellation; %s: %w", ownership, cleanupErr)
		gate.Lock()
		status.CleanupError = unsafe.Error()
		gate.Unlock()
		obs.Logger(ctx).Error("harvester daemon unsafe cleanup", obs.FieldErr, unsafe.Error(), "path", paths.DaemonLog(runtime.Paths.Home))
		serveErr = errors.Join(serveErr, unsafe)
	}
	grace, cancelGrace := context.WithTimeout(context.Background(), window)
	drainErr := gate.wait(grace)
	cancelGrace()
	cleanup, cancelCleanup := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancelCleanup()
	if drainErr != nil {
		// Keep health reachable while cancellation reaps per-request browser workers.
		cancelRequests()
		if cleanupErr := gate.wait(cleanup); cleanupErr != nil {
			markUnsafe(cleanupErr)
			// Bounded callers fail visibly; the owner must not exit and unlock live work.
			_ = gate.wait(context.Background())
		}
		serveErr = errors.Join(serveErr, drainErr)
	}
	resourcesDone := make(chan error, 1)
	go func() { resourcesDone <- closeResources() }()
	select {
	case err := <-resourcesDone:
		serveErr = errors.Join(serveErr, err)
	case <-cleanup.Done():
		markUnsafe(fmt.Errorf("close owned worker resources: %w", cleanup.Err()))
		serveErr = errors.Join(serveErr, <-resourcesDone)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), max(drainWindow, cleanupTimeout))
	defer cancel()
	for _, server := range servers {
		if err := server.Shutdown(shutdown); err != nil {
			serveErr = errors.Join(serveErr, fmt.Errorf("drain daemon: %w", err), server.Close())
		}
	}
	return serveErr
}
