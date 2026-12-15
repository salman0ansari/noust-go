// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64) && cgo

package deliveryworker

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"time"
)

const frameLimit = 1500 * time.Millisecond
const replyLimit = time.Second

type inbound struct {
	command command
	err     error
}

func readFrame(r *bufio.Reader, in *os.File) (command, error) {
	if in.SetReadDeadline(time.Time{}) != nil {
		return command{}, errProtocol
	}
	first, err := r.ReadByte()
	if err == io.EOF {
		return command{}, io.EOF
	}
	if err != nil || first != '{' || in.SetReadDeadline(time.Now().Add(frameLimit)) != nil {
		return command{}, errProtocol
	}
	tail, err := r.ReadSlice('\n')
	if err != nil || len(tail) >= frameBytes {
		return command{}, errProtocol
	}
	var frame [frameBytes]byte
	frame[0] = first
	n := copy(frame[1:], tail)
	q, ok := parseCommand(frame[:n+1])
	if !ok {
		return command{}, errProtocol
	}
	return q, nil
}

func readCommands(ctx context.Context, in *os.File) (<-chan inbound, <-chan struct{}) {
	queue := make(chan inbound)
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := bufio.NewReaderSize(in, frameBytes)
		for {
			q, err := readFrame(reader, in)
			select {
			case queue <- inbound{q, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return queue, done
}

func writeReply(ctx context.Context, reply *os.File, r receipt) error {
	line, err := json.Marshal(r)
	if err != nil || len(line)+1 > receiptBytes {
		return errProtocol
	}
	line = append(line, '\n')
	within, cancel := context.WithTimeout(ctx, replyLimit)
	defer cancel()
	deadline, _ := within.Deadline()
	if within.Err() != nil || reply.SetWriteDeadline(deadline) != nil {
		return errProtocol
	}
	stop := context.AfterFunc(within, func() { _ = reply.Close() })
	defer stop()
	if n, err := reply.Write(line); err != nil || n != len(line) || within.Err() != nil {
		return errProtocol
	}
	return nil
}
