package daemon

import (
	"context"
	"errors"
	"os"
	"time"
)

// endpointCheckEvery is the gap between two looks at the daemon's own endpoint; a test shortens it.
var endpointCheckEvery = 12 * time.Second

// endpointMissLimit consecutive looks, about a minute of them, must find the endpoint lost.
const endpointMissLimit = 5

// endpointWatch counts the consecutive looks that found an idle daemon's endpoint lost.
type endpointWatch struct{ misses int }

// observe records one look and reports that the daemon has to end.
func (w *endpointWatch) observe(gone, busy bool) bool {
	if !gone || busy {
		w.misses = 0
		return false
	}
	w.misses++
	return w.misses >= endpointMissLimit
}

// endpointGone says why no client can reach the daemon that published own at socket, empty while one
// still can. A socket that cannot be read is unknown, never gone.
func endpointGone(socket string, own os.FileInfo) string {
	current, err := os.Lstat(socket)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "its socket is gone"
	case err == nil && !os.SameFile(own, current):
		return "its socket belongs to another daemon"
	}
	return ""
}

// watchEndpoint sends why the daemon has to end once its endpoint stays lost while it is idle; admission
// is already closed by then. A daemon serving a call, draining or handing off is never ended here.
func watchEndpoint(ctx context.Context, gate *admission, socket string, own os.FileInfo) <-chan string {
	lost := make(chan string, 1)
	every := endpointCheckEvery
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		var watch endpointWatch
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			reason := endpointGone(socket, own)
			gate.Lock()
			ends := watch.observe(reason != "", gate.draining || gate.handingOff || gate.serving > 0)
			if ends {
				gate.draining = true
			}
			gate.Unlock()
			if ends {
				lost <- reason
				return
			}
		}
	}()
	return lost
}
