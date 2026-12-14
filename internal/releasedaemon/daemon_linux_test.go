// SPDX-License-Identifier: AGPL-3.0-or-later

package releasedaemon

import (
	"context"
	"io"
	"net"
	"net/http"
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
