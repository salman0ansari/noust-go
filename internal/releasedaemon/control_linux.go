// SPDX-License-Identifier: AGPL-3.0-or-later

package releasedaemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticserve"
)

const (
	controlSize  = 512
	controlLimit = 1500 * time.Millisecond
	captureLimit = 4 * time.Second
	replyLimit   = time.Second
)

type handoffFrame struct {
	Expected        uint64 `json:"expect_generation"`
	ExpectedCurrent string `json:"expect_current"`
	Current         string `json:"current"`
	Tree            string `json:"sha256"`
	Index           string `json:"index_sha256"`
}

type handoffReceipt struct {
	Status     string `json:"status"`
	Generation uint64 `json:"generation"`
	Current    string `json:"current"`
	Tree       string `json:"sha256"`
	Index      string `json:"index_sha256"`
	IndexBytes int64  `json:"index_bytes"`
}

func parseHandoff(frame []byte) (handoffFrame, bool) {
	var request handoffFrame
	if len(frame) < 2 || len(frame) > controlSize || frame[len(frame)-1] != '\n' ||
		json.Unmarshal(frame[:len(frame)-1], &request) != nil {
		return handoffFrame{}, false
	}
	// Byte-canonical framing denies unknown fields, omitted zero values,
	// duplicates, alternate ordering, trailing data and whitespace.
	canonical, err := json.Marshal(request)
	return request, err == nil && bytes.Equal(canonical, frame[:len(frame)-1])
}

func accessMode(fd int, mode uintptr) bool {
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	return errno == 0 && flags&syscall.O_ACCMODE == mode
}

// Validate all roles before taking a descriptor or touching any flags.
// fd0 may be closed, but any open stdio pipe cannot also be a private input.
func controlPipe(out io.Writer) (*os.File, error) {
	file, ok := out.(*os.File)
	if !ok || file == nil || file != os.Stdout {
		return nil, ErrNotify
	}
	var info [5]syscall.Stat_t
	for fd := range info {
		if err := syscall.Fstat(fd, &info[fd]); err != nil && !(fd == 0 && err == syscall.EBADF) {
			return nil, ErrNotify
		}
	}
	uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
	for _, fd := range []int{1, 3, 4} {
		if !privatePipeMetadata(info[fd], uid, gid) {
			return nil, ErrNotify
		}
		for peer := range info {
			if peer != fd && samePipe(info[fd], info[peer]) {
				return nil, ErrNotify
			}
		}
	}
	if !anonymousPipe("/proc/self/fd/1") || !anonymousPipe("/proc/self/fd/3") ||
		!anonymousPipe("/proc/self/fd/4") || !pipeWriteOnly(1) || !pipeWriteOnly(3) ||
		!accessMode(4, syscall.O_RDONLY) {
		return nil, ErrNotify
	}
	d, err := syscall.Open("/proc/self/fd/4", syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrNotify
	}
	var opened, original syscall.Stat_t
	if syscall.Fstat(d, &opened) != nil || !privatePipeMetadata(opened, uid, gid) || !samePipe(opened, info[4]) ||
		!accessMode(d, syscall.O_RDONLY) || syscall.Fstat(4, &original) != nil || !samePipe(original, opened) {
		_ = syscall.Close(d)
		return nil, ErrNotify
	}
	owned := os.NewFile(uintptr(d), "owned static handoff control pipe")
	if owned == nil {
		_ = syscall.Close(d)
		return nil, ErrNotify
	}
	if owned.SetReadDeadline(time.Time{}) != nil {
		_ = owned.Close()
		return nil, ErrNotify
	}
	if syscall.Close(4) != nil {
		_ = owned.Close()
		return nil, ErrNotify
	}
	return owned, nil
}

// No idle deadline from launch. Start a deadline at the first byte of each
// frame; any malformed, oversized, partial or failed frame ends management.
func readHandoff(r *bufio.Reader, f *os.File) ([]byte, error) {
	if f.SetReadDeadline(time.Time{}) != nil {
		return nil, ErrNotify
	}
	first, err := r.ReadByte()
	if err != nil || first != '{' {
		return nil, ErrNotify
	}
	if f.SetReadDeadline(time.Now().Add(controlLimit)) != nil {
		return nil, ErrNotify
	}
	tail, err := r.ReadSlice('\n')
	if err != nil || len(tail) >= controlSize {
		return nil, ErrNotify
	}
	var frame [controlSize]byte
	frame[0] = first
	n := copy(frame[1:], tail)
	return frame[:n+1], nil
}

func runControl(ctx context.Context, in, out *os.File, held *staticserve.HeldPreview) {
	stop := context.AfterFunc(ctx, func() { _ = in.Close() })
	defer stop()
	defer in.Close()
	defer out.Close()
	reader := bufio.NewReaderSize(in, controlSize)
	for ctx.Err() == nil {
		raw, err := readHandoff(reader, in)
		if err != nil || ctx.Err() != nil {
			return
		}
		request, ok := parseHandoff(raw)
		if !ok {
			return
		}
		verify, cancel := context.WithTimeout(ctx, captureLimit)
		status := held.Status()
		accepted := false
		if release.ValidCheckPins(request.ExpectedCurrent, request.Tree, request.Index) {
			status, accepted = held.Handoff(verify, request.Expected, request.ExpectedCurrent, request.Current, request.Tree, request.Index)
		}
		cancel()
		word := "rejected"
		if accepted {
			word = "accepted"
		}
		record := handoffReceipt{Status: word, Generation: status.Number, Current: status.Current, Tree: status.SHA256,
			Index: status.IndexSHA256, IndexBytes: status.IndexBytes}
		line, err := json.Marshal(record)
		if err != nil || ctx.Err() != nil {
			return
		}

		// This write is outside the release lease. An accepted change with
		// an unavailable acknowledgement is uncertain to the supervisor;
		// do not restore or repeat it. The same GET can check served truth.
		reply, finish := context.WithTimeout(ctx, replyLimit)
		err = writeSupervisor(reply, out, append(line, '\n'))
		finish()
		if err != nil {
			return
		}
	}
}
