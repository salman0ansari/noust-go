// SPDX-License-Identifier: AGPL-3.0-or-later

package releasedaemon

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStrictHandoffFrames(t *testing.T) {
	frame := handoffFrame{ExpectedCurrent: "20260101-000000-nogit", Current: "20260101-000001-nogit",
		Tree: strings.Repeat("a", 64), Index: strings.Repeat("b", 64)}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	line := string(raw) + "\n"
	if got, ok := parseHandoff([]byte(line)); !ok || got != frame {
		t.Fatal("valid canonical frame refused")
	}
	for _, bad := range []string{
		string(raw),
		" " + line,
		strings.Replace(line, "\"expect_generation\":0,", "", 1),
		strings.Replace(line, "\"expect_generation\":0,", "\"expect_generation\":0,\"expect_generation\":0,", 1),
		strings.Replace(line, "\"expect_generation\":0,", "\"expect_generation\":0,\"root\":\"/other\",", 1),
		strings.Replace(line, "\"expect_generation\":0,", "\"expect_generation\":-1,", 1),
		strings.Replace(line, "\"expect_generation\":0,", "\"expect_generation\":18446744073709551616,", 1),
		line + line, strings.Repeat("a", controlSize+1) + "\n",
	} {
		if _, ok := parseHandoff([]byte(bad)); ok {
			t.Fatal("non-canonical, ambiguous or malformed frame accepted")
		}
	}
}

func TestHandoffInputCancelsAndPartialDeadline(t *testing.T) {
	for _, test := range []string{"idle-cancel", "partial-timeout"} {
		t.Run(test, func(t *testing.T) {
			fd := make([]int, 2)
			if syscall.Pipe2(fd, syscall.O_CLOEXEC|syscall.O_NONBLOCK) != nil {
				t.Fatal("private pipe")
			}
			in, out := os.NewFile(uintptr(fd[0]), "read"), os.NewFile(uintptr(fd[1]), "write")
			defer in.Close()
			defer out.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stop := context.AfterFunc(ctx, func() { _ = in.Close() })
			defer stop()
			done := make(chan error, 1)
			if test == "partial-timeout" {
				if _, err := out.Write([]byte("{")); err != nil {
					t.Fatal("partial frame fixture")
				}
			}
			go func() { _, err := readHandoff(bufio.NewReaderSize(in, controlSize), in); done <- err }()
			begin := time.Now()
			if test == "idle-cancel" {
				cancel()
			}
			select {
			case err := <-done:
				if err == nil || test == "partial-timeout" && time.Since(begin) < time.Second {
					t.Fatal("partial or canceled input produced a usable frame")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("supervisor input did not end")
			}
		})
	}
}
