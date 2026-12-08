//go:build !windows

package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path"
	"path/filepath"
	"sync"
	"testing"
)

// remoteWedge is a bare git repository served over smart HTTP by git
// http-backend, with a gate that can hold one request for a git service until
// the client hangs up. The hold is on the remote's side, so it reaches every
// git a run starts against the remote by URL — lit's own ls-remote and the
// git push Dolt runs — and a mirror run in-process meets it with no change to
// the process's PATH. Every request the gate does not hold is served.
type remoteWedge struct {
	t   testing.TB
	url string

	mu sync.Mutex
	// gate is the hold armed for the next request of its service; nil holds
	// none.
	gate *wedgeGate
	// shutdown ends a held request whose client never hangs up, so the
	// server can close after a test that failed before cutting it.
	shutdown chan struct{}
}

// wedgeGate is one armed hold: the git service it holds the next request
// for, and that request's arrival (engaged) and its client's hang-up
// (released).
type wedgeGate struct {
	service           string
	engaged, released chan struct{}
}

// serveRemote serves the bare repository at bare, whose directory names it in
// the URL, and pushes to it are accepted.
func serveRemote(t *testing.T, bare string) *remoteWedge {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is needed to serve the remote: %v", err)
	}
	runGit(t, bare, "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1"}}
	w := &remoteWedge{t: t, shutdown: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if released, held := w.holds(serviceOf(r)); held {
			// net/http sees a client hang up only once the request's body
			// has been read, so the hold reads it first. A read the hang-up
			// cuts short ends the same way: the request's context is done.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-w.shutdown:
			}
			close(released)
			return
		}
		// http-backend reads a request body by its length; a chunked body
		// would reach it with none.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
		backend.ServeHTTP(rw, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(w.shutdown) })
	w.url = srv.URL + "/" + filepath.Base(bare)
	return w
}

// serviceOf is the git service a smart-HTTP request is for: named in the
// query of the ref advertisement, and as the last path element of the
// exchange that follows it.
func serviceOf(r *http.Request) string {
	if service := r.URL.Query().Get("service"); service != "" {
		return service
	}
	return path.Base(r.URL.Path)
}

// hold arms the gate: the next request for service is held until its client
// hangs up. It returns the request's arrival and its client's hang-up. A gate
// armed while an earlier arm still waits for its request fails the test: the
// earlier arm's arrival would never come. [LAW:no-silent-failure]
func (w *remoteWedge) hold(service string) (engaged, released <-chan struct{}) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.gate != nil {
		w.t.Fatalf("the remote's gate is armed for %s and still waiting; it cannot also hold %s", w.gate.service, service)
	}
	w.gate = &wedgeGate{service: service, engaged: make(chan struct{}), released: make(chan struct{})}
	return w.gate.engaged, w.gate.released
}

// holds reports whether a request for service is the one the gate holds, and
// disarms the gate if it is, so only that one request waits.
func (w *remoteWedge) holds(service string) (released chan struct{}, held bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	gate := w.gate
	if gate == nil || service != gate.service {
		return nil, false
	}
	w.gate = nil
	close(gate.engaged)
	return gate.released, true
}
