// SPDX-License-Identifier: AGPL-3.0-or-later

// Package releasedaemon starts one pinned, private Go static release in the
// foreground. It neither selects releases nor runs anything from them.
package releasedaemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

const (
	probeLimit = 8 * time.Second
	drainLimit = 5 * time.Second
	maxHeader  = 4096
	maxIndex   = 16 << 20
)

var (
	ErrStartup = errors.New("could not start and verify the private static service")
	ErrNotify  = errors.New("could not notify the private service supervisor")
	ErrStop    = errors.New("static service did not stop gracefully")
)

type ready struct {
	Status     string  `json:"status"`
	LocalOnly  bool    `json:"local_only"`
	Endpoint   string  `json:"endpoint"`
	Current    string  `json:"current"`
	Tree       string  `json:"sha256"`
	Index      string  `json:"index_sha256"`
	IndexBytes int64   `json:"index_bytes"`
	Generation *uint64 `json:"generation,omitempty"`
}

// Run owns the inherited capability pipe. It publishes a secret only on
// that pipe and a nonsecret READY line only after verifying actual bytes.
// The supplied signal context stops admission but not in-flight requests.
func Run(ctx context.Context, approval staticserve.Approval, capFD int, out io.Writer) error {
	return run(ctx, approval, capFD, out, false)
}

// RunReload enables only explicitly supervised same-process handoff.
func RunReload(ctx context.Context, approval staticserve.Approval, out io.Writer) error {
	return run(ctx, approval, 3, out, true)
}

type servicePreview interface {
	http.Handler
	Authorize(*http.Request) error
	Close() error
}

func run(ctx context.Context, approval staticserve.Approval, capFD int, out io.Writer, reload bool) error {
	if ctx == nil || ctx.Err() != nil || out == nil ||
		os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		return ErrStartup
	}
	var control *os.File
	if reload {
		var err error
		control, err = controlPipe(out)
		if err != nil {
			return err
		}
		defer control.Close()
	}
	notification, err := readyPipe(out)
	if err != nil {
		return err
	}
	defer notification.Close()
	capability, err := capabilityPipe(capFD)
	if err != nil {
		return err
	}
	defer capability.Close()

	startup, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	listener, client, peer, e := connect(startup)
	if e != nil {
		return ErrStartup
	}
	defer listener.Close()
	defer client.Close()
	defer peer.Close()
	bound := listener.Addr().(*net.TCPAddr).AddrPort()
	address := netip.AddrPortFrom(bound.Addr().Unmap(), bound.Port())
	var preview servicePreview
	var held *staticserve.HeldPreview
	if reload {
		held, e = staticserve.NewHeld(startup, approval, address)
		preview = held
	} else {
		preview, e = staticserve.New(startup, approval, address)
	}
	if e != nil {
		return ErrStartup
	}
	defer preview.Close()

	endpoint := address.String()
	srv := newServer(preview)
	ln := newBoundedListener(listener, peer)
	done := make(chan error, 1)
	go func(result chan<- error) { result <- srv.Serve(ln) }(done)
	defer func() {
		if done != nil {
			_ = srv.Close()
			<-done
		}
	}()
	secret, size, e := probe(startup, client, preview, address, approval)
	defer clear(secret)
	if e != nil || startup.Err() != nil || client.Close() != nil {
		return ErrStartup
	}
	select {
	case <-done:
		done = nil
		return ErrStartup
	default:
	}
	capCtx, capCancel := context.WithTimeout(startup, time.Second)
	notifyErr := notifyCapability(capCtx, capability, secret)
	capCancel()
	clear(secret)
	if notifyErr != nil {
		return notifyErr
	}

	receipt := ready{
		Status: "ready", LocalOnly: true, Endpoint: endpoint,
		Current: approval.Current, Tree: approval.SHA256,
		Index: approval.IndexSHA256, IndexBytes: size,
	}
	if reload {
		zero := uint64(0)
		receipt.Generation = &zero
	}
	line, err := json.Marshal(receipt)
	if err != nil {
		return ErrNotify
	}
	line = append(line, '\n')
	// A successful capability write is not readiness. Recheck both the
	// parent/startup context and the serving goroutine before notifying.
	if startup.Err() != nil {
		return ErrStartup
	}
	select {
	case <-done:
		done = nil
		return ErrStartup
	default:
	}
	if err := writeSupervisor(startup, notification, line); err != nil {
		return err
	}
	cancel()
	var controlDone <-chan struct{}
	stopControl := func() {}
	if reload {
		commands, stop := context.WithCancel(ctx)
		stopControl = stop
		finished := make(chan struct{})
		controlDone = finished
		go func() {
			defer close(finished)
			runControl(commands, control, notification, held)
		}()
		defer stop()
	} else {
		_ = notification.Close()
	}
	select {
	case <-done:
		// Unexpected Serve return is not a successful stop.
		done = nil
		stopControl()
		_ = srv.Close()
		_ = awaitControl(controlDone, drainLimit)
		return ErrStop
	case <-ctx.Done():
		deadline := time.Now().Add(drainLimit)
		stopControl()
		err := drain(srv, time.Until(deadline))
		serveErr := <-done
		done = nil
		if !awaitControl(controlDone, time.Until(deadline)) || err != nil || !errors.Is(serveErr, http.ErrServerClosed) {
			return ErrStop
		}
		return nil
	}
}

func awaitControl(done <-chan struct{}, left time.Duration) bool {
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	default:
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func newServer(handler http.Handler) *http.Server {
	s := &http.Server{
		Handler: handler, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 2 * time.Second, MaxHeaderBytes: maxHeader,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     log.New(io.Discard, "", 0),
	}
	s.SetKeepAlivesEnabled(false)
	return s
}

func drain(server *http.Server, within time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
		return ErrStop
	}
	return nil
}

// connect pre-pairs the readiness exchange before sending authorization.
// It uses the listener that will keep serving; never dial a port that might
// have already been returned to the OS and reused by an unrelated service.
func connect(ctx context.Context) (*net.TCPListener, net.Conn, *net.TCPConn, error) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, nil, nil, ErrStartup
	}
	ok := false
	defer func() {
		if !ok {
			_ = l.Close()
		}
	}()
	local := l.Addr().(*net.TCPAddr)
	addr := local.AddrPort()
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline || addr.Port() < 1024 || addr.Addr().Unmap() != netip.MustParseAddr("127.0.0.1") ||
		l.SetDeadline(deadline) != nil {
		return nil, nil, nil, ErrStartup
	}
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	d := net.Dialer{}
	client, err := d.DialContext(ctx, "tcp4", local.String())
	if err != nil {
		return nil, nil, nil, ErrStartup
	}
	defer func() {
		if !ok {
			_ = client.Close()
		}
	}()
	peer, err := l.AcceptTCP()
	if err != nil {
		return nil, nil, nil, ErrStartup
	}
	defer func() {
		if !ok {
			_ = peer.Close()
		}
	}()
	if peer.LocalAddr().String() != local.String() || client.RemoteAddr().String() != local.String() ||
		peer.RemoteAddr().String() != client.LocalAddr().String() || l.SetDeadline(time.Time{}) != nil {
		return nil, nil, nil, ErrStartup
	}
	ok = true
	return l, client, peer, nil
}
