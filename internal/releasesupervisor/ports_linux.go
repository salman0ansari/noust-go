// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

const (
	frameLimit = 1500 * time.Millisecond
	replyLimit = time.Second
)

func pipeMeta(s syscall.Stat_t) bool {
	return s.Mode&syscall.S_IFMT == syscall.S_IFIFO && s.Mode&07777 == 0600 &&
		s.Uid == uint32(os.Geteuid()) && s.Gid == uint32(os.Getegid())
}

func sameInode(a, b syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino
}

func fdMode(fd int, mode uintptr) bool {
	flags, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	return e == 0 && flags&syscall.O_ACCMODE == mode
}

func anonymous(path string) bool {
	target, err := os.Readlink(path)
	return err == nil && strings.HasPrefix(target, "pipe:[") && strings.HasSuffix(target, "]")
}

// OpenOwnedPorts supplies the same validated private pipe boundary to
// another local foreground actor. The caller owns only the reopened FDs.
func OpenOwnedPorts(out io.Writer) (*os.File, *os.File, error) { return openPorts(out) }

// Reopen, rather than dup, to avoid changing the caller's shared status
// flags. Never close or write the original stdin/stdout/stderr descriptors.
func openPorts(out io.Writer) (*os.File, *os.File, error) {
	file, ok := out.(*os.File)
	if !ok || file == nil || file != os.Stdout {
		return nil, nil, ErrBoundary
	}
	var meta [3]syscall.Stat_t
	for i := range meta {
		if syscall.Fstat(i, &meta[i]) != nil {
			return nil, nil, ErrBoundary
		}
	}
	if !pipeMeta(meta[0]) || !pipeMeta(meta[1]) || sameInode(meta[0], meta[1]) ||
		sameInode(meta[0], meta[2]) || sameInode(meta[1], meta[2]) ||
		!anonymous("/proc/self/fd/0") || !anonymous("/proc/self/fd/1") ||
		!fdMode(0, syscall.O_RDONLY) || !fdMode(1, syscall.O_WRONLY) {
		return nil, nil, ErrBoundary
	}
	in := reopenPipe("/proc/self/fd/0", 0, syscall.O_RDONLY, meta[0])
	if in == nil {
		return nil, nil, ErrBoundary
	}
	reply := reopenPipe("/proc/self/fd/1", 1, syscall.O_WRONLY, meta[1])
	if reply == nil {
		in.Close()
		return nil, nil, ErrBoundary
	}
	if in.SetReadDeadline(time.Time{}) != nil || reply.SetWriteDeadline(time.Time{}) != nil {
		in.Close()
		reply.Close()
		return nil, nil, ErrBoundary
	}
	return in, reply, nil
}

func reopenPipe(path string, original int, mode uintptr, initial syscall.Stat_t) *os.File {
	fd, err := syscall.Open(path, int(mode)|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	var opened, current syscall.Stat_t
	if syscall.Fstat(fd, &opened) != nil || syscall.Fstat(original, &current) != nil ||
		!pipeMeta(opened) || !sameInode(initial, opened) || !sameInode(opened, current) ||
		!fdMode(fd, mode) || !fdMode(original, mode) {
		_ = syscall.Close(fd)
		return nil
	}
	f := os.NewFile(uintptr(fd), "private supervisor pipe")
	if f == nil {
		_ = syscall.Close(fd)
	}
	return f
}

func readCommand(r *bufio.Reader, in *os.File) (command, error) {
	if in.SetReadDeadline(time.Time{}) != nil {
		return command{}, ErrProtocol
	}
	first, err := r.ReadByte()
	if err == io.EOF {
		return command{}, io.EOF // clean closure, not a partial command
	}
	if err != nil || first != '{' || in.SetReadDeadline(time.Now().Add(frameLimit)) != nil {
		return command{}, ErrProtocol
	}
	tail, err := r.ReadSlice('\n')
	if err != nil || len(tail) >= commandSize {
		return command{}, ErrProtocol
	}
	var frame [commandSize]byte
	frame[0] = first
	n := copy(frame[1:], tail)
	if q, valid := parseCommand(frame[:n+1]); valid {
		return q, nil
	}
	return command{}, ErrProtocol
}

func writeReceipt(ctx context.Context, reply *os.File, frame []byte) error {
	if len(frame) == 0 || len(frame) > receiptSize {
		return ErrProtocol
	}
	within, cancel := context.WithTimeout(ctx, replyLimit)
	defer cancel()
	deadline, _ := within.Deadline()
	if within.Err() != nil || reply.SetWriteDeadline(deadline) != nil {
		return ErrProtocol
	}
	stop := context.AfterFunc(within, func() { _ = reply.Close() })
	defer stop()
	if n, err := reply.Write(frame); err != nil || n != len(frame) || within.Err() != nil {
		return ErrProtocol
	}
	return nil
}
