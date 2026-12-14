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
	"strings"
	"sync"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

func privatePipeMetadata(info syscall.Stat_t, uid, gid uint32) bool {
	return info.Mode&syscall.S_IFMT == syscall.S_IFIFO && info.Mode&07777 == 0600 &&
		info.Uid == uid && info.Gid == gid
}

func samePipe(a, b syscall.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }

func anonymousPipe(path string) bool {
	link, err := os.Readlink(path)
	return err == nil && strings.HasPrefix(link, "pipe:[") && strings.HasSuffix(link, "]")
}

func pipeWriteOnly(fd int) bool {
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	return errno == 0 && flags&syscall.O_ACCMODE == syscall.O_WRONLY
}

func capabilityPipe(fd int) (*os.File, error) {
	if fd != 3 {
		return nil, ErrNotify
	}
	if !anonymousPipe("/proc/self/fd/3") {
		return nil, ErrNotify
	}
	uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
	var pipe syscall.Stat_t
	if syscall.Fstat(fd, &pipe) != nil || !privatePipeMetadata(pipe, uid, gid) {
		return nil, ErrNotify
	}
	// A duplicated stdout/stderr pipe is still an anonymous pipe. Refuse
	// aliases before touching flags shared with any other open descriptor.
	// Do not wrap, close or otherwise change stdio, even on a malformed
	// invocation. Require both output descriptors to be open to compare.
	for _, ordinary := range []int{1, 2} {
		var info syscall.Stat_t
		if syscall.Fstat(ordinary, &info) != nil || samePipe(pipe, info) {
			return nil, ErrNotify
		}
	}
	if !pipeWriteOnly(fd) {
		return nil, ErrNotify
	}
	out, err := reopenSupervisorPipe("/proc/self/fd/3", "owned service capability pipe", pipe)
	if err != nil {
		return nil, err
	}
	// Only close the validated fd 3 this command was handed. Keeping the
	// original writer open would prevent EOF on the supervisor's reader.
	// The new writer has separate status flags, even on startup refusal.
	var current syscall.Stat_t
	if syscall.Fstat(fd, &current) != nil || !samePipe(pipe, current) || syscall.Close(fd) != nil {
		_ = out.Close()
		return nil, ErrNotify
	}
	return out, nil
}

// Reopen only the caller's vetted stdout pipe as a distinct open file
// description. O_NONBLOCK then cannot change stdout or the supervisor's
// writer flags. We never wrap/close the caller's fd 1 or fd 2.
func readyPipe(writer io.Writer) (*os.File, error) {
	const path = "/proc/self/fd/1"
	file, ok := writer.(*os.File)
	var before, stderr syscall.Stat_t
	uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
	if !ok || file == nil || file != os.Stdout || !anonymousPipe(path) ||
		syscall.Fstat(1, &before) != nil || !privatePipeMetadata(before, uid, gid) || !pipeWriteOnly(1) ||
		syscall.Fstat(2, &stderr) != nil || samePipe(before, stderr) {
		return nil, ErrNotify
	}
	return reopenSupervisorPipe(path, "owned service readiness pipe", before)
}

func reopenSupervisorPipe(path, name string, before syscall.Stat_t) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrNotify
	}
	var after syscall.Stat_t
	if syscall.Fstat(fd, &after) != nil || !privatePipeMetadata(after, before.Uid, before.Gid) || !samePipe(before, after) {
		_ = syscall.Close(fd)
		return nil, ErrNotify
	}
	owned := os.NewFile(uintptr(fd), name)
	if owned == nil {
		_ = syscall.Close(fd)
		return nil, ErrNotify
	}
	return owned, nil
}

// Both frames are small enough to write atomically to Linux pipes. A full
// pipe never delays receipt or shutdown beyond the caller's deadline.
func writeSupervisor(ctx context.Context, f *os.File, frame []byte) error {
	if ctx == nil || f == nil || len(frame) == 0 || len(frame) > 512 {
		return ErrNotify
	}
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil || f.SetWriteDeadline(deadline) != nil {
		return ErrNotify
	}
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	if n, err := f.Write(frame); err != nil || n != len(frame) || ctx.Err() != nil {
		return ErrNotify
	}
	return nil
}

func notifyCapability(ctx context.Context, f *os.File, secret []byte) error {
	if f == nil {
		return ErrNotify
	}
	defer f.Close()
	if len(secret) != 65 || secret[64] != '\n' {
		return ErrNotify
	}
	return writeSupervisor(ctx, f, secret)
}

func probe(ctx context.Context, c net.Conn, p interface{ Authorize(*http.Request) error }, endpoint netip.AddrPort,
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
