// SPDX-License-Identifier: AGPL-3.0-or-later

package releasedaemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

func capabilityPipe(fd int) (*os.File, error) {
	if fd != 3 {
		return nil, ErrNotify
	}
	link, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil || !strings.HasPrefix(link, "pipe:[") || !strings.HasSuffix(link, "]") {
		return nil, ErrNotify
	}
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	if errno != 0 || flags&syscall.O_ACCMODE != syscall.O_WRONLY || syscall.SetNonblock(fd, true) != nil {
		return nil, ErrNotify
	}
	syscall.CloseOnExec(fd)
	out := os.NewFile(uintptr(fd), "inherited capability pipe")
	if out == nil {
		return nil, ErrNotify
	}
	info, err := out.Stat()
	if err != nil || info.Mode().Type() != os.ModeNamedPipe {
		_ = out.Close()
		return nil, ErrNotify
	}
	return out, nil
}

func notifyCapability(f *os.File, secret []byte) error {
	if len(secret) != 65 || secret[64] != '\n' || f.SetWriteDeadline(time.Now().Add(time.Second)) != nil {
		return ErrNotify
	}
	n, err := f.Write(secret)
	closeErr := f.Close()
	if err != nil || closeErr != nil || n != len(secret) {
		return ErrNotify
	}
	return nil
}

func probe(ctx context.Context, c net.Conn, p *staticserve.Preview, endpoint netip.AddrPort,
	approved staticserve.Approval) ([]byte, int64, error) {
	deadline, ok := ctx.Deadline()
	if !ok || c.SetDeadline(deadline) != nil {
		return nil, 0, ErrStartup
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+endpoint.String()+"/index.html", nil)
	if err != nil || p.Authorize(req) != nil {
		return nil, 0, ErrStartup
	}
	raw, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok || len(raw) != 64 {
		return nil, 0, ErrStartup
	}
	req.Close = true
	err = req.Write(c)
	req.Header.Del("Authorization")
	if err != nil {
		return nil, 0, ErrStartup
	}
	limited := &io.LimitedReader{R: c, N: maxHeader}
	wire := bufio.NewReader(limited)
	response, err := http.ReadResponse(wire, req)
	if err != nil {
		return nil, 0, ErrStartup
	}
	// The caller closes the socket even on validation failure. Do not drain
	// an unverified or unbounded response on an error path.
	size := response.ContentLength
	if response.StatusCode != http.StatusOK || response.ProtoMajor != 1 || response.ProtoMinor != 1 ||
		!response.Close || size <= 0 || size > maxIndex || len(response.TransferEncoding) != 0 || len(response.Trailer) != 0 {
		return nil, 0, ErrStartup
	}
	index, err := hex.DecodeString(approved.IndexSHA256)
	if err != nil || len(index) != sha256.Size {
		return nil, 0, ErrStartup
	}
	for key, value := range map[string]string{
		"Content-Type": "application/octet-stream", "Content-Disposition": `attachment; filename="index.bin"`,
		"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff",
		"X-Noust-Tree-SHA256": approved.SHA256, "Repr-Digest": "sha-256=:" + base64.StdEncoding.EncodeToString(index) + ":",
	} {
		if values := response.Header.Values(key); len(values) != 1 || values[0] != value {
			return nil, 0, ErrStartup
		}
	}
	for _, forbidden := range []string{"Set-Cookie", "Content-Encoding", "Authorization", "Location"} {
		if response.Header.Values(forbidden) != nil {
			return nil, 0, ErrStartup
		}
	}
	limited.N += size + 1
	h := sha256.New()
	n, err := io.Copy(h, response.Body)
	if err != nil || n != size || !bytes.Equal(h.Sum(nil), index) {
		return nil, 0, ErrStartup
	}
	if _, err = wire.ReadByte(); err != io.EOF || ctx.Err() != nil {
		return nil, 0, ErrStartup
	}
	if response.Body.Close() != nil {
		return nil, 0, ErrStartup
	}
	secret := make([]byte, 65)
	copy(secret, raw)
	secret[64] = '\n'
	return secret, size, nil
}

// Limit an unprivileged local peer's concurrent connections (in addition
// to the preview's single bounded verification). Close also wakes a blocked
// Accept while shutdown waits for already accepted connections to drain.
type boundedListener struct {
	*net.TCPListener
	first   net.Conn
	active  chan struct{}
	closing chan struct{}
	once    sync.Once
}

func newBoundedListener(l *net.TCPListener, first net.Conn) *boundedListener {
	return &boundedListener{TCPListener: l, first: first, active: make(chan struct{}, 8), closing: make(chan struct{})}
}

func (l *boundedListener) Accept() (net.Conn, error) {
	select {
	case l.active <- struct{}{}:
	case <-l.closing:
		return nil, net.ErrClosed
	}
	select {
	case <-l.closing:
		<-l.active
		return nil, net.ErrClosed
	default:
	}
	connection := l.first
	if connection != nil {
		l.first = nil
	} else {
		c, err := l.TCPListener.AcceptTCP()
		if err != nil {
			<-l.active
			return nil, err
		}
		connection = c
	}
	return &boundedConn{Conn: connection, finished: func() { <-l.active }}, nil
}

func (l *boundedListener) Close() error {
	l.once.Do(func() { close(l.closing) })
	return l.TCPListener.Close()
}

type boundedConn struct {
	net.Conn
	finished func()
	once     sync.Once
}

func (c *boundedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.finished)
	return err
}
