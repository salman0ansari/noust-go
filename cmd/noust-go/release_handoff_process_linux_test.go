// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type nativeHandoffFrame struct {
	ExpectGeneration uint64 `json:"expect_generation"`
	ExpectCurrent    string `json:"expect_current"`
	Current          string `json:"current"`
	Tree             string `json:"sha256"`
	Index            string `json:"index_sha256"`
}

type nativeHandoffReceipt struct {
	Status     string  `json:"status"`
	Local      bool    `json:"local_only,omitempty"`
	Endpoint   string  `json:"endpoint,omitempty"`
	Generation *uint64 `json:"generation"`
	Current    string  `json:"current"`
	Tree       string  `json:"sha256"`
	Index      string  `json:"index_sha256"`
	IndexBytes int64   `json:"index_bytes"`
}

type nativeHandoffView struct {
	tree, index, repr string
	body              []byte
}

type nativeHandoffChild struct {
	cmd        *exec.Cmd
	stdout     *os.File
	read       *bufio.Reader
	control    *os.File
	token      []byte
	secretHome string
	stderr     bytes.Buffer
	waited     bool
	endpoint   string
}

func (c *nativeHandoffChild) receipt(t *testing.T) nativeHandoffReceipt {
	t.Helper()
	nativeStaticMust(t, c.stdout.SetReadDeadline(time.Now().Add(7*time.Second)))
	frame, err := c.read.ReadSlice('\n')
	if err != nil || !json.Valid(frame) || bytes.Contains(frame, c.token) || bytes.Contains(frame, []byte(c.secretHome)) {
		t.Fatal("missing, invalid, or sensitive foreground receipt")
	}
	var got nativeHandoffReceipt
	decode := json.NewDecoder(bytes.NewReader(frame))
	decode.DisallowUnknownFields()
	nativeStaticMust(t, decode.Decode(&got))
	if got.Generation == nil {
		t.Fatal("foreground receipt did not include a generation")
	}
	return got
}

func nativeHandoffCheck(t *testing.T, receipt nativeHandoffReceipt, status, id string, generation uint64, v nativeHandoffView) {
	t.Helper()
	if receipt.Status != status || receipt.Current != id || receipt.Generation == nil || *receipt.Generation != generation ||
		receipt.Tree != v.tree || receipt.Index != v.index || receipt.IndexBytes != int64(len(v.body)) {
		t.Fatalf("unexpected foreground %s receipt for generation %d", status, generation)
	}
}

func nativeHandoffStart(t *testing.T, bin, home, root, id string, a nativeHandoffView) *nativeHandoffChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	t.Cleanup(cancel)
	c := &nativeHandoffChild{secretHome: filepath.Dir(home)}
	c.cmd = exec.CommandContext(ctx, bin, "release", "serve-reload-local", "--root", root,
		"--current", id, "--sha256", a.tree, "--index-sha256", a.index, "--bind", "127.0.0.1:0", "--cap-fd", "3")
	c.cmd.Dir = home
	c.cmd.Env = []string{"PATH=", "HOME=" + home, "TMPDIR=" + home, "LC_ALL=C", "TZ=UTC",
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"NOUST_DATA_DIR=" + filepath.Join(home, "state")}
	c.cmd.Stderr = &c.stderr
	out, err := c.cmd.StdoutPipe()
	nativeStaticMust(t, err)
	c.stdout = out.(*os.File)
	c.read = bufio.NewReaderSize(out, 768)
	t.Cleanup(func() { _ = out.Close() })
	capRead, capWrite, err := os.Pipe()
	nativeStaticMust(t, err)
	defer capRead.Close()
	defer capWrite.Close()
	controlRead, controlWrite, err := os.Pipe()
	nativeStaticMust(t, err)
	defer controlRead.Close()
	c.control = controlWrite
	t.Cleanup(func() { _ = controlWrite.Close() })
	c.cmd.ExtraFiles = []*os.File{capWrite, controlRead}
	nativeStaticMust(t, c.cmd.Start())
	t.Cleanup(func() {
		if !c.waited {
			_ = c.cmd.Process.Kill()
			_ = c.cmd.Wait()
		}
		clear(c.token)
	})
	nativeStaticMust(t, capWrite.Close())
	nativeStaticMust(t, controlRead.Close())
	nativeStaticMust(t, capRead.SetReadDeadline(time.Now().Add(10*time.Second)))
	c.token, err = io.ReadAll(io.LimitReader(capRead, 66))
	if err != nil || len(c.token) != 65 || c.token[64] != '\n' {
		t.Fatal("no valid private capability frame")
	}
	c.token = c.token[:64]
	decoded := make([]byte, 32)
	_, err = hex.Decode(decoded, c.token)
	nativeStaticMust(t, err)
	clear(decoded)
	r := c.receipt(t)
	nativeHandoffCheck(t, r, "ready", id, 0, a)
	addr, err := netip.ParseAddrPort(r.Endpoint)
	if err != nil || !r.Local || addr.Addr() != netip.MustParseAddr("127.0.0.1") || addr.Port() < 1024 {
		t.Fatal("foreground process did not bind one private loopback endpoint")
	}
	c.endpoint = r.Endpoint
	return c
}

func (c *nativeHandoffChild) send(t *testing.T, f nativeHandoffFrame, status, id string, generation uint64, v nativeHandoffView) {
	t.Helper()
	data, err := json.Marshal(f)
	nativeStaticMust(t, err)
	data = append(data, '\n')
	nativeStaticMust(t, c.control.SetWriteDeadline(time.Now().Add(time.Second)))
	n, err := c.control.Write(data)
	if err != nil || n != len(data) {
		t.Fatal("could not send complete private control frame")
	}
	ack := c.receipt(t)
	if ack.Local || ack.Endpoint != "" {
		t.Fatal("unexpected endpoint data in a handoff acknowledgement")
	}
	nativeHandoffCheck(t, ack, status, id, generation, v)
	// No respawn: this is the PID originally started and kept until TERM.
	nativeStaticMust(t, c.cmd.Process.Signal(syscall.Signal(0)))
}

func (c *nativeHandoffChild) observeRetiredControlDeadline(t *testing.T) {
	t.Helper()
	nativeStaticMust(t, c.control.Close())
	nativeStaticMust(t, c.stdout.SetReadDeadline(time.Now().Add(160*time.Millisecond)))
	line, err := c.read.ReadSlice('\n')
	if len(line) != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("retired control must yield a bounded missing-ACK result, not stdout EOF or another record")
	}
	nativeStaticMust(t, c.cmd.Process.Signal(syscall.Signal(0)))
}

func (c *nativeHandoffChild) stop(t *testing.T) {
	t.Helper()
	nativeStaticMust(t, c.stdout.SetReadDeadline(time.Now().Add(7*time.Second)))
	nativeStaticMust(t, c.cmd.Process.Signal(syscall.SIGTERM))
	rest, err := io.ReadAll(io.LimitReader(c.read, 769))
	wait := c.cmd.Wait()
	c.waited = true
	if err != nil || wait != nil || len(rest) != 0 || c.stderr.Len() != 0 {
		t.Fatal("owned foreground process did not stop cleanly on TERM")
	}
	conn, err := net.DialTimeout("tcp4", c.endpoint, 300*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Fatal("listener survived the original process")
	}
}

type nativeHandoffTraffic struct {
	mu       sync.Mutex
	client   http.Client
	endpoint string
	token    []byte
	views    [3]nativeHandoffView
	min, max atomic.Uint64
}

func (p *nativeHandoffTraffic) exchange(method string, exact *uint64) (uint64, error) {
	// One request at a time, including explicit HEAD/GET edge checks. Fresh
	// connections, no redirects, proxy, range reads or application retries.
	p.mu.Lock()
	defer p.mu.Unlock()
	floor := p.min.Load()
	req, err := http.NewRequest(method, "http://"+p.endpoint+"/index.html", nil)
	if err != nil {
		return 0, errors.New("could not construct the loopback request")
	}
	req.Header.Set("Authorization", "Bearer "+string(p.token))
	res, err := p.client.Do(req)
	if err != nil {
		return 0, errors.New("authorized loopback request failed without retry")
	}
	defer res.Body.Close()
	generationText := res.Header.Get("X-Noust-Generation")
	gen, err := strconv.ParseUint(generationText, 10, 64)
	if err != nil || gen >= uint64(len(p.views)) || strconv.FormatUint(gen, 10) != generationText ||
		gen < floor || gen > p.max.Load() || (exact != nil && gen != *exact) {
		return 0, errors.New("response generation was missing, premature, stale, or out of bounds")
	}
	v := p.views[gen]
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(len(v.body))+1))
	if err != nil || res.StatusCode != 200 || res.ContentLength != int64(len(v.body)) ||
		res.Header.Get("X-Noust-Tree-SHA256") != v.tree || res.Header.Get("Repr-Digest") != v.repr ||
		res.Header.Get("Content-Disposition") != "attachment; filename=\"index.bin\"" ||
		res.Header.Get("Set-Cookie") != "" || res.Header.Get("Authorization") != "" {
		return 0, errors.New("authorized request returned incomplete or inconsistent representation metadata")
	}
	if method == http.MethodHead {
		if len(body) != 0 {
			return 0, errors.New("HEAD unexpectedly returned a body")
		}
	} else if !bytes.Equal(body, v.body) || nativeStaticHash(body) != v.index {
		return 0, errors.New("GET did not match a complete independently pinned generation")
	}
	return gen, nil
}

func (p *nativeHandoffTraffic) check(t *testing.T, method string, exact uint64) {
	t.Helper()
	_, err := p.exchange(method, &exact)
	nativeStaticMust(t, err)
}

type nativeHandoffDiskStamp struct {
	mode          fs.FileMode
	dev, ino      uint64
	size, changed int64
	body          string
}

func nativeHandoffSnapshot(t *testing.T, root string) map[string]nativeHandoffDiskStamp {
	t.Helper()
	out := make(map[string]nativeHandoffDiskStamp)
	var total int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		fi, err := entry.Info()
		if err != nil {
			return err
		}
		s, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || len(out) >= 256 || fi.Size() > 2<<20 {
			return errors.New("private fixture exceeded proof bounds")
		}
		value := nativeHandoffDiskStamp{mode: fi.Mode(), dev: uint64(s.Dev), ino: uint64(s.Ino), size: fi.Size(), changed: fi.ModTime().UnixNano()}
		switch {
		case fi.Mode().IsRegular():
			total += fi.Size()
			if total > 4<<20 {
				return errors.New("private fixture bytes exceeded proof budget")
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value.body = nativeStaticHash(b)
		case fi.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			value.body = link
		case fi.IsDir():
		default:
			return errors.New("unexpected object in private fixture")
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out[rel] = value
		return nil
	})
	nativeStaticMust(t, err)
	return out
}

func nativeHandoffAssertSnapshot(t *testing.T, root string, before map[string]nativeHandoffDiskStamp) {
	t.Helper()
	if !maps.Equal(before, nativeHandoffSnapshot(t, root)) {
		t.Fatal("foreground read, handoff, or stop changed owned fixture disk state")
	}
}

func nativeHandoffMaterialize(t *testing.T, home string) ([2]nativeHandoffView, [2]nativeStaticFixture, [2]string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "static-runtime", "fixture.json"))
	nativeStaticMust(t, err)
	if nativeStaticHash(raw) != nativeStaticFixtureSHA {
		t.Fatal("pinned foreground fixture drift")
	}
	var fixture struct {
		Versions map[string]nativeStaticFixture
	}
	nativeStaticMust(t, json.Unmarshal(raw, &fixture))
	var views [2]nativeHandoffView
	var fixtures [2]nativeStaticFixture
	var sources [2]string
	for i, label := range []string{"alpha", "beta"} {
		expected := fixture.Versions[label]
		fixtures[i] = expected
		sources[i] = filepath.Join(home, label)
		v := nativeHandoffView{tree: expected.Tree, index: expected.Index}
		for _, f := range expected.Files {
			switch f.Path {
			case "index.html", "assets/nested/fixture.bin", "assets/site.css":
			default:
				t.Fatal("unexpected path in the pinned foreground fixture")
			}
			if nativeStaticHash(f.Body) != f.SHA256 {
				t.Fatal("pinned fixture content drift")
			}
			path := filepath.Join(sources[i], filepath.FromSlash(f.Path))
			nativeStaticMust(t, os.MkdirAll(filepath.Dir(path), 0700))
			nativeStaticMust(t, os.WriteFile(path, f.Body, 0600))
			if f.Path == "index.html" {
				v.body = f.Body
			}
		}
		dig, err := hex.DecodeString(v.index)
		nativeStaticMust(t, err)
		if len(v.body) == 0 || nativeStaticHash(v.body) != v.index {
			t.Fatal("missing independently pinned index")
		}
		v.repr = "sha-256=:" + base64.StdEncoding.EncodeToString(dig) + ":"
		views[i] = v
	}
	if bytes.Equal(views[0].body, views[1].body) || views[0].tree == views[1].tree || views[0].index == views[1].index {
		t.Fatal("foreground fixture does not distinguish A from B")
	}
	return views, fixtures, sources
}

// One owned foreground process and one issued capability throughout. A and B
// are only synthetic static artifacts; publishing and rollback are explicit
// separate CLI invocations, never side effects of the foreground daemon.
func TestNativeStaticHandoffProcess(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_STATIC_CLI"), os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("supply the SHA-256-pinned installed noust-go executable")
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		t.Fatal("foreground proof requires an ordinary Linux account")
	}
	nativeStaticPinCLI(t, bin, pin)
	home, err := os.MkdirTemp("/tmp", "noust-handoff-process-")
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	root, daemonHome := filepath.Join(home, "workspace"), filepath.Join(home, "foreground-home")
	nativeStaticMust(t, os.Mkdir(daemonHome, 0700))
	beforeHome := nativeHandoffSnapshot(t, daemonHome)
	views, fixture, sources := nativeHandoffMaterialize(t, home)
	run := func(input []byte, op string, flags ...string) nativeStaticReceipt {
		t.Helper()
		body := nativeStaticRun(t, bin, home, input, 0, append([]string{op, "--root", root}, flags...)...)
		return nativeStaticStatus(t, body)
	}
	publish := func(i int, previous string) string {
		t.Helper()
		f := fixture[i]
		args := []string{"--source", sources[i], "--commit", f.Commit}
		review := nativeStaticRun(t, bin, home, nil, 0,
			append([]string{"review-local", "--root", root}, args...)...)
		receipt := nativeStaticStatus(t, review)
		if receipt.ExpectedCurrent != previous || receipt.SHA256 != f.Tree || receipt.IndexSHA256 != f.Index {
			t.Fatal("review neither pins the independent source nor the disk selection")
		}
		out := run(review, "publish-local", append(args, "--sha256", f.Tree, "--review", "-")...)
		if out.Current == "" || out.Current == previous || !strings.Contains(out.Current, "-"+f.Commit) {
			t.Fatal("no distinct on-disk release was published")
		}
		nativeStaticCheckProof(t, out, out.Current, previous, f)
		nativeStaticReadback(t, root, out.Current, f)
		return out.Current
	}
	_ = nativeStaticRun(t, bin, home, nil, 0, "init", "--root", root)
	aID := publish(0, "")
	diskA := nativeHandoffSnapshot(t, root)
	c := nativeHandoffStart(t, bin, daemonHome, root, aID, views[0])

	transport := &http.Transport{DisableCompression: true, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	p := &nativeHandoffTraffic{endpoint: c.endpoint, token: c.token,
		views: [3]nativeHandoffView{views[0], views[1], views[0]},
		client: http.Client{Timeout: 3 * time.Second, Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	fault := make(chan error, 1)
	seen := [3]chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	var count [3]int
	go func() {
		defer close(done)
		tick := time.NewTicker(4 * time.Millisecond)
		defer tick.Stop()
		var prev uint64
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				g, err := p.exchange(http.MethodGet, nil)
				if err != nil || g < prev {
					if err == nil {
						err = errors.New("foreground generation regressed in the uninterrupted GET stream")
					}
					fault <- err
					return
				}
				prev = g
				count[g]++
				if count[g] == 1 {
					close(seen[g])
				}
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	sampled := func(g uint64) {
		t.Helper()
		select {
		case err := <-fault:
			t.Fatal(err)
		case <-seen[g]:
		case <-time.After(3 * time.Second):
			t.Fatalf("no clean serial GET sampled generation %d", g)
		}
	}
	sampled(0)
	p.check(t, http.MethodHead, 0)
	nativeHandoffAssertSnapshot(t, root, diskA)

	// A remains visible even after a real independent writer selects B.
	bID := publish(1, aID)
	diskB := nativeHandoffSnapshot(t, root)
	p.check(t, http.MethodGet, 0)
	p.check(t, http.MethodHead, 0)
	c.send(t, nativeHandoffFrame{0, aID, bID, views[1].tree, views[0].index}, "rejected", aID, 0, views[0])
	c.send(t, nativeHandoffFrame{1, aID, bID, views[1].tree, views[1].index}, "rejected", aID, 0, views[0])
	p.check(t, http.MethodGet, 0)
	nativeHandoffAssertSnapshot(t, root, diskB)
	p.max.Store(1)
	c.send(t, nativeHandoffFrame{0, aID, bID, views[1].tree, views[1].index}, "accepted", bID, 1, views[1])
	p.min.Store(1)
	sampled(1)
	p.check(t, http.MethodHead, 1)
	nativeHandoffAssertSnapshot(t, root, diskB)

	// B remains visible through the independent disk rollback. The delayed
	// generation-0 request has valid A content pins but must not select it.
	rollback := run(nil, "rollback-local", "--expect", bID, "--id", aID)
	nativeStaticCheckProof(t, rollback, aID, bID, fixture[0])
	nativeStaticReadback(t, root, aID, fixture[0])
	diskRollback := nativeHandoffSnapshot(t, root)
	p.check(t, http.MethodGet, 1)
	c.send(t, nativeHandoffFrame{0, bID, aID, views[0].tree, views[0].index}, "rejected", bID, 1, views[1])
	p.check(t, http.MethodHead, 1)
	nativeHandoffAssertSnapshot(t, root, diskRollback)
	p.max.Store(2)
	c.send(t, nativeHandoffFrame{1, bID, aID, views[0].tree, views[0].index}, "accepted", aID, 2, views[0])
	p.min.Store(2)
	sampled(2)
	p.check(t, http.MethodHead, 2)

	// A quiet retired management pipe is not a stopped stdout descriptor.
	// Read once with a supervisor deadline, then inspect served truth.
	c.observeRetiredControlDeadline(t)
	p.check(t, http.MethodGet, 2)
	nativeHandoffAssertSnapshot(t, root, diskRollback)
	nativeHandoffAssertSnapshot(t, daemonHome, beforeHome)

	cancel()
	<-done
	select {
	case err := <-fault:
		t.Fatal(err)
	default:
	}
	t.Logf("foreground serial exact GET samples by generation: %d/%d/%d", count[0], count[1], count[2])
	c.stop(t)
	nativeHandoffAssertSnapshot(t, root, diskRollback)
	nativeHandoffAssertSnapshot(t, daemonHome, beforeHome)
}
