// SPDX-License-Identifier: AGPL-3.0-or-later

package releasepreview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptrace"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticserve"
)

var local = netip.MustParseAddrPort("127.0.0.1:0")

type fixture struct {
	workspace release.PrivateWorkspace
	source    release.Source
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f fixture) cli(t *testing.T, op string, args ...string) []byte {
	t.Helper()
	var out, stderr bytes.Buffer
	argv := append([]string{op, "--root", f.workspace.Root}, args...)
	if release.Run(context.Background(), argv, &out, &stderr) != 0 || stderr.Len() != 0 {
		t.Fatalf("release %s failed", op)
	}
	return out.Bytes()
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("requires an ordinary user")
	}
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	f := fixture{release.PrivateWorkspace{Root: filepath.Join(dir, "owned")}, release.Source{Dir: filepath.Join(dir, "source")}}
	check(t, os.Mkdir(f.source.Dir, 0700))
	f.cli(t, "init")
	return f
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (f fixture) publish(t *testing.T, body string) staticserve.Approval {
	t.Helper()
	check(t, os.WriteFile(filepath.Join(f.source.Dir, "index.html"), []byte(body), 0600))
	var pin release.Pin
	check(t, json.Unmarshal(f.cli(t, "review-local", "--source", f.source.Dir), &pin))
	// Independently approve the exact file and complete tree before publish.
	tree := sha(fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body))
	if pin.SHA256 != tree || pin.IndexSHA256 != sha(body) {
		t.Fatal("unexpected source")
	}
	proof, err := f.workspace.Publish(context.Background(), f.source, pin)
	check(t, err)
	return staticserve.Approval{Workspace: f.workspace, Current: proof.Current, SHA256: tree, IndexSHA256: sha(body)}
}

func sockets(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	check(t, err)
	var found []string
	for _, e := range entries {
		if dst, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && strings.HasPrefix(dst, "socket:[") {
			found = append(found, dst)
		}
	}
	return found
}

func refused(t *testing.T, r Result, err, want error) {
	t.Helper()
	if err != want || r.Current != "" || r.SHA256 != "" || r.IndexSHA256 != "" || r.IndexBytes != 0 || r.Data != nil {
		t.Fatalf("refusal returned metadata or wrong verdict: got %v want %v", err, want)
	}
}

func TestFetchReviewedRelease(t *testing.T) {
	f := newFixture(t)
	before := sockets(t)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:0")
	var observed atomic.Bool
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		WroteHeaderField: func(string, []string) { observed.Store(true) },
		ConnectStart:     func(string, string) { observed.Store(true) },
	})
	first := f.publish(t, "private-sample")
	probe := func(a staticserve.Approval, m Method, body string) {
		t.Helper()
		r, err := Fetch(ctx, a, local, m)
		check(t, err)
		if r.Current != a.Current || r.SHA256 != a.SHA256 || r.IndexSHA256 != sha(body) || r.IndexBytes != int64(len(body)) ||
			m == Get && string(r.Data) != body || m == Head && r.Data != nil {
			t.Fatal("wrong receipt or payload")
		}
		b, err := json.Marshal(r)
		check(t, err)
		display := string(b) + fmt.Sprintf("%+v %#v", r, r)
		for _, forbidden := range []string{"Data", "Bearer ", "http://", f.workspace.Root, body, base64.StdEncoding.EncodeToString([]byte(body))} {
			if strings.Contains(display, forbidden) {
				t.Fatal("display leak")
			}
		}
		if !slices.Equal(sockets(t), before) || observed.Load() {
			t.Fatal("open sockets or inherited trace")
		}
	}
	probe(first, Get, "private-sample")
	probe(first, Head, "private-sample")
	// Use multiple TCP segments; the payload is untrusted data, not HTML
	// to render. No value is printed, even on a comparison failure.
	body := strings.Repeat("<strong>static</strong>\x00", 8192)
	second := f.publish(t, body)
	r, err := Fetch(ctx, first, local, Get)
	refused(t, r, err, ErrVerification)
	probe(second, Get, body)
	probe(second, Head, body)
	f.cli(t, "rollback-local", "--expect", second.Current, "--id", first.Current)
	r, err = Fetch(ctx, second, local, Head)
	refused(t, r, err, ErrVerification)
	probe(first, Get, "private-sample")
	t.Log("ephemeral HTTP/1.1 GET + HEAD, new selection, stale refusal, verified rollback; no sockets retained")
}

func TestFetchRefusesUnsafeInput(t *testing.T) {
	f := newFixture(t)
	a := f.publish(t, "approved")
	before := sockets(t)
	ctx := context.Background()
	for _, v := range []string{"0.0.0.0:0", "[::]:0", "[::1]:0", "127.0.0.1:80", "127.0.0.1:41009", "127.0.0.2:0", "192.0.2.1:0", "[::ffff:127.0.0.1]:0"} {
		r, err := Fetch(ctx, a, netip.MustParseAddrPort(v), Get)
		refused(t, r, err, ErrRequest)
	}
	r, err := Fetch(ctx, a, local, 0)
	refused(t, r, err, ErrRequest)
	for _, mutate := range []func(*staticserve.Approval){
		func(p *staticserve.Approval) { p.SHA256 = sha("wrong tree") },
		func(p *staticserve.Approval) { p.IndexSHA256 = sha("wrong content") },
		func(p *staticserve.Approval) { p.Current = "20000101-123456-nogit" },
		func(p *staticserve.Approval) { p.Workspace.Root = f.source.Dir },
	} {
		other := a
		mutate(&other)
		r, err = Fetch(ctx, other, local, Get)
		refused(t, r, err, ErrVerification)
	}
	check(t, os.WriteFile(filepath.Join(a.Workspace.Root, "releases", a.Current, "index.html"), []byte("modified"), 0600))
	for _, m := range []Method{Get, Head} {
		r, err = Fetch(ctx, a, local, m)
		refused(t, r, err, ErrVerification)
	}
	if !slices.Equal(sockets(t), before) {
		t.Fatal("socket leaked after refusal")
	}
}

func TestCancellationAndAdmission(t *testing.T) {
	f := newFixture(t)
	a := f.publish(t, "checked")
	before := sockets(t)
	bg := context.Background()
	canceled, cancel := context.WithCancel(bg)
	cancel()
	r, err := Fetch(canceled, a, local, Get)
	refused(t, r, err, context.Canceled)
	expired, cancel := context.WithTimeout(bg, -1)
	defer cancel()
	r, err = Fetch(expired, a, local, Head)
	refused(t, r, err, context.DeadlineExceeded)
	checking.Lock()
	r, err = Fetch(bg, a, local, Get)
	checking.Unlock()
	refused(t, r, err, ErrBusy)

	// Cancel while a large, reviewed response is being prepared. Do not
	// depend on scheduler speed: success is permitted only for a completed
	// check, and interruption must never return a partial receipt.
	a = f.publish(t, strings.Repeat("x", 1<<20))
	deadline, cancel := context.WithTimeout(bg, time.Millisecond)
	defer cancel()
	r, err = Fetch(deadline, a, local, Get)
	if err != nil {
		refused(t, r, err, context.DeadlineExceeded)
	} else if len(r.Data) != 1<<20 || sha(string(r.Data)) != a.IndexSHA256 {
		t.Fatal("partial success")
	}
	if !slices.Equal(sockets(t), before) {
		t.Fatal("socket leaked after cancellation")
	}
	_, err = Fetch(bg, a, local, Head)
	check(t, err)
}
