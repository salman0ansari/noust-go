// SPDX-License-Identifier: AGPL-3.0-or-later

package releasepreview

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

// Pair both ends privately. Reject even an unrelated local connection that
// won the race to connect. Retire the listening socket before creating the
// bearer; no separate dial after authorization can hit a reused port.
func connect(ctx context.Context) (net.Conn, *net.TCPConn, error) {
	bind := netip.MustParseAddrPort(loopback)
	l, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(bind))
	if err != nil {
		return nil, nil, ErrLoopback
	}
	defer l.Close()
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	addr := l.Addr().(*net.TCPAddr).AddrPort()
	if addr.Addr() != bind.Addr() || addr.Port() < 1024 || l.SetDeadline(time.Now().Add(handshake)) != nil {
		return nil, nil, ErrLoopback
	}
	dialer := net.Dialer{Timeout: handshake}
	client, err := dialer.DialContext(ctx, "tcp4", addr.String())
	if err != nil {
		return nil, nil, ErrLoopback
	}
	peer, err := l.AcceptTCP()
	if err != nil {
		client.Close()
		return nil, nil, ErrLoopback
	}
	if peer.LocalAddr().String() != addr.String() || client.RemoteAddr().String() != addr.String() ||
		peer.RemoteAddr().String() != client.LocalAddr().String() || peer.RemoteAddr().(*net.TCPAddr).AddrPort().Addr() != bind.Addr() {
		peer.Close()
		client.Close()
		return nil, nil, ErrLoopback
	}
	return client, peer, nil
}

// oneConn passes the already paired socket to net/http exactly once. There
// is no system listener left. The exchange retains ownership on all paths.
type oneConn struct {
	conn  net.Conn
	taken bool
}

func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }
func (*oneConn) Close() error     { return nil }
func (l *oneConn) Accept() (net.Conn, error) {
	if l.taken {
		return nil, net.ErrClosed
	}
	l.taken = true
	return l.conn, nil
}

func exchange(ctx context.Context, a staticserve.Approval, method Method) (Result, error) {
	client, peer, err := connect(ctx)
	if err != nil {
		return Result{}, err
	}
	closeBoth := func() {
		_ = client.Close()
		_ = peer.Close()
	}
	var done <-chan struct{}
	defer func() {
		closeBoth()
		if done != nil {
			<-done
		}
	}()
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	addr := peer.LocalAddr().(*net.TCPAddr).AddrPort()
	preview, err := staticserve.New(ctx, a, addr)
	if err != nil {
		return Result{}, ErrVerification
	}
	defer preview.Close()

	verb := http.MethodGet
	if method == Head {
		verb = http.MethodHead
	}
	req, err := http.NewRequestWithContext(ctx, verb, "http://"+addr.String()+"/index.html", nil)
	if err != nil || preview.Authorize(req) != nil {
		return Result{}, ErrVerification
	}
	req.Close = true
	closed := make(chan struct{})
	srv := &http.Server{
		Handler:                      preview,
		BaseContext:                  func(net.Listener) context.Context { return ctx },
		DisableGeneralOptionsHandler: true,
		MaxHeaderBytes:               maxHeaders,
		ReadHeaderTimeout:            handshake,
		ReadTimeout:                  handshake,
		WriteTimeout:                 lifetime,
		IdleTimeout:                  handshake,
		ErrorLog:                     log.New(io.Discard, "", 0),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed {
				close(closed)
			}
		},
	}
	srv.SetKeepAlivesEnabled(false)
	// Serve starts one goroutine and exits synchronously at the second
	// Accept. Join that goroutine even when the client gives up early.
	single := &oneConn{conn: peer}
	err = srv.Serve(single)
	if !single.taken {
		return Result{}, ErrLoopback
	}
	done = closed
	if !errors.Is(err, net.ErrClosed) {
		return Result{}, ErrLoopback
	}

	// Write one HTTP/1.1 request directly. No environment proxies, redirects,
	// cookie jars, DNS, transport hooks or automatic retries are involved.
	err = req.Write(client)
	req.Header.Del("Authorization")
	if err != nil {
		return Result{}, ErrLoopback
	}
	return verify(client, req, a)
}
