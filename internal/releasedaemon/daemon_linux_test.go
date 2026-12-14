// SPDX-License-Identifier: AGPL-3.0-or-later

package releasedaemon

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/staticserve"
)

func TestServiceDrain(t *testing.T) {
	for _, graceful := range []bool{true, false} {
		name := "closes-stuck-handler"
		if graceful {
			name = "completes-inflight-handler"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			entered, finish, handlerDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
			server := newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(handlerDone)
				close(entered)
				select {
				case <-finish:
					_, _ = io.WriteString(w, "complete")
				case <-r.Context().Done():
				}
			}))
			defer server.Close()
			closing := make(chan struct{})
			server.RegisterOnShutdown(func() { close(closing) })
			go func() { _ = server.Serve(listener) }()
			result := make(chan string, 1)
			go func() {
				client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
				res, err := client.Get("http://" + listener.Addr().String() + "/")
				if err != nil {
					result <- ""
					return
				}
				defer res.Body.Close()
				body, err := io.ReadAll(res.Body)
				if err != nil {
					result <- ""
					return
				}
				result <- string(body)
			}()
			dead, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			await := func(c <-chan struct{}) {
				t.Helper()
				select {
				case <-c:
				case <-dead.Done():
					t.Fatal("drain test deadline exceeded")
				}
			}
			await(entered)
			stopped := make(chan error, 1)
			grace := 200 * time.Millisecond
			if graceful {
				grace = 2 * time.Second
			}
			go func() { stopped <- drain(server, grace) }()
			await(closing)
			if graceful {
				select {
				case <-stopped:
					t.Fatal("graceful drain did not wait")
				default:
				}
				close(finish)
			}
			select {
			case err := <-stopped:
				if graceful && err != nil || !graceful && err != ErrStop {
					t.Fatal("incorrect drain outcome")
				}
			case <-dead.Done():
				t.Fatal("server did not stop")
			}
			await(handlerDone)
			select {
			case got := <-result:
				if graceful && got != "complete" || !graceful && got != "" {
					t.Fatal("unexpected response during drain")
				}
			case <-dead.Done():
				t.Fatal("client did not finish")
			}
		})
	}
}

func TestServiceRefusesMissingInputs(t *testing.T) {
	var nilContext context.Context
	if err := Run(nilContext, staticserve.Approval{}, 3, io.Discard); err != ErrStartup {
		t.Fatal("missing context accepted")
	}
	if err := Run(context.Background(), staticserve.Approval{}, 3, nil); err != ErrStartup {
		t.Fatal("missing output accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, staticserve.Approval{}, 3, io.Discard); err != ErrStartup {
		t.Fatal("canceled activation accepted")
	}
}

func TestServiceCapabilityMetadata(t *testing.T) {
	const uid, gid = 24001, 24002
	good := syscall.Stat_t{Mode: syscall.S_IFIFO | 0600, Uid: uid, Gid: gid, Dev: 47, Ino: 42}
	if !privatePipeMetadata(good, uid, gid) {
		t.Fatal("private owned pipe metadata refused")
	}
	for _, bad := range []syscall.Stat_t{
		{Mode: syscall.S_IFIFO | 0640, Uid: uid, Gid: gid},
		{Mode: syscall.S_IFIFO | 0400, Uid: uid, Gid: gid},
		{Mode: syscall.S_IFIFO | syscall.S_ISUID | 0600, Uid: uid, Gid: gid},
		{Mode: syscall.S_IFREG | 0600, Uid: uid, Gid: gid},
		{Mode: syscall.S_IFIFO | 0600, Uid: uid + 1, Gid: gid},
		{Mode: syscall.S_IFIFO | 0600, Uid: uid, Gid: gid + 1},
	} {
		if privatePipeMetadata(bad, uid, gid) {
			t.Fatal("unsafe metadata accepted")
		}
	}
	if !samePipe(good, syscall.Stat_t{Dev: 47, Ino: 42}) ||
		samePipe(good, syscall.Stat_t{Dev: 48, Ino: 42}) ||
		samePipe(good, syscall.Stat_t{Dev: 47, Ino: 43}) {
		t.Fatal("descriptor identity must compare both device and inode")
	}
	if notifyCapability(context.Background(), nil, make([]byte, 65)) != ErrNotify {
		t.Fatal("missing output pipe accepted")
	}
}

func TestServiceReceiptDeadline(t *testing.T) {
	fd := make([]int, 2)
	if err := syscall.Pipe2(fd, syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	r := os.NewFile(uintptr(fd[0]), "filled receipt pipe reader")
	w := os.NewFile(uintptr(fd[1]), "filled receipt pipe writer")
	defer r.Close()
	defer w.Close()
	var written int
	var block [4096]byte
	for written < 1<<20 {
		n, err := syscall.Write(fd[1], block[:])
		if err == syscall.EAGAIN {
			break
		}
		if err != nil || n <= 0 {
			t.Fatal("could not fill private fixture pipe")
		}
		written += n
	}
	if written == 0 || written >= 1<<20 {
		t.Fatal("unexpected private pipe capacity")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if writeSupervisor(ctx, w, []byte("ready\n")) != ErrNotify || time.Since(started) < 50*time.Millisecond {
		t.Fatal("would wait on a full readiness pipe past the deadline")
	}
	_ = w.Close()
	got, err := io.ReadAll(io.LimitReader(r, int64(written)+1))
	if err != nil || len(got) != written {
		t.Fatal("deadline wrote a spurious receipt")
	}
}
