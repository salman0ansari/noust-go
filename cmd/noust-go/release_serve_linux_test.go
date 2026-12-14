// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/release"
)

func TestReleaseServeArguments(t *testing.T) {
	good := []string{"--root", "/tmp/PRIVATE", "--current", "20261230-235959-nogit",
		"--sha256", strings.Repeat("a", 64), "--index-sha256", strings.Repeat("b", 64),
		"--bind", "127.0.0.1:0", "--cap-fd", "3"}
	if _, ok := parseReleaseServe(good); !ok {
		t.Fatal("valid private service request refused")
	}
	for _, bad := range [][]string{
		slices.Delete(slices.Clone(good), 10, 12), append(slices.Clone(good), "--head"),
		append(slices.Clone(good), "--cap-fd", "3"), nil,
	} {
		if _, ok := parseReleaseServe(bad); ok {
			t.Fatal("wrong argument shape accepted")
		}
	}
	for i, value := range map[int]string{1: "a/relative", 3: "current", 5: "z", 7: "z", 9: "0.0.0.0:0", 10: "--token", 11: "1"} {
		bad := slices.Clone(good)
		bad[i] = value
		var out, stderr bytes.Buffer
		if got := runReleaseServe(context.Background(), bad, &out, &stderr); got != 2 || out.Len() != 0 || stderr.Len() == 0 ||
			strings.Contains(stderr.String(), "PRIVATE") {
			t.Fatal("invalid argument accepted or leaked")
		}
	}
	for _, args := range [][]string{{"--help"}, {"release", "serve-local", "--help"}} {
		if !bytes.Contains(localCommand(t, context.Background(), 0, args...), []byte(releaseServeUsage)) {
			t.Fatal("CLI service help missing")
		}
	}
}

func serviceBin(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("NOUST_TEST_STATIC_CLI")
	if bin == "" {
		t.Skip("supply pinned noust-go executable with NOUST_TEST_STATIC_CLI and NOUST_TEST_STATIC_CLI_SHA256")
	}
	digest := os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if !filepath.IsAbs(bin) || len(digest) != 64 {
		t.Fatal("need absolute executable and exact SHA-256")
	}
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal("could not open pinned executable")
	}
	defer f.Close()
	info, err := f.Stat()
	b, buildErr := buildinfo.Read(f)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128<<20 || buildErr != nil ||
		b.Path != "github.com/salman0ansari/noust-go/cmd/noust-go" {
		t.Fatal("expected bounded native Go executable")
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, 128<<20+1)); err != nil || hex.EncodeToString(h.Sum(nil)) != digest {
		t.Fatal("executable differs from trusted pin")
	}
	return bin
}

type serviceReceipt struct {
	Status      string `json:"status"`
	LocalOnly   bool   `json:"local_only"`
	Endpoint    string `json:"endpoint"`
	Current     string `json:"current"`
	SHA256      string `json:"sha256"`
	IndexSHA256 string `json:"index_sha256"`
	IndexBytes  int64  `json:"index_bytes"`
}

type serviceChild struct {
	cmd     *exec.Cmd
	pipe    *bufio.Reader
	stderr  *bytes.Buffer
	receipt serviceReceipt
	token   []byte
	waited  bool
}

func startService(t *testing.T, bin, home string, args []string) *serviceChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	child := &serviceChild{cmd: exec.CommandContext(ctx, bin, args...), stderr: new(bytes.Buffer)}
	child.cmd.Env = []string{"PATH=", "HOME=" + home, "TMPDIR=" + home}
	child.cmd.Dir = home
	child.cmd.Stderr = child.stderr
	out, err := child.cmd.StdoutPipe()
	if err != nil {
		t.Fatal("stdout pipe unavailable")
	}
	defer func() {
		if child.cmd.Process == nil {
			_ = out.Close()
		}
	}()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal("capability pipe unavailable")
	}
	defer r.Close()
	defer w.Close()
	child.cmd.ExtraFiles = []*os.File{w}
	if child.cmd.Start() != nil {
		t.Fatal("could not start pinned CLI")
	}
	t.Cleanup(func() {
		if !child.waited {
			_ = child.cmd.Process.Kill()
			_ = child.cmd.Wait()
		}
		clear(child.token)
	})
	_ = w.Close()
	for _, file := range []*os.File{r, out.(*os.File)} {
		if file.SetReadDeadline(time.Now().Add(13*time.Second)) != nil {
			t.Fatal("supervisor pipe deadline unavailable")
		}
	}
	child.token, err = io.ReadAll(io.LimitReader(r, 66))
	if err != nil || len(child.token) != 65 || child.token[64] != '\n' {
		t.Fatal("no fresh capability received")
	}
	child.token = child.token[:64]
	var decoded [32]byte
	if _, err := hex.Decode(decoded[:], child.token); err != nil {
		t.Fatal("invalid capability framing")
	}
	clear(decoded[:])
	child.pipe = bufio.NewReaderSize(out, 768)
	line, err := child.pipe.ReadSlice('\n')
	if err != nil || bytes.Contains(line, child.token) || bytes.Contains(line, []byte(home)) {
		t.Fatal("missing readiness or sensitive output")
	}
	jsonLine := json.NewDecoder(bytes.NewReader(line))
	jsonLine.DisallowUnknownFields()
	if jsonLine.Decode(&child.receipt) != nil {
		t.Fatal("invalid readiness receipt")
	}
	addr, err := netip.ParseAddrPort(child.receipt.Endpoint)
	if err != nil || addr.Addr() != netip.MustParseAddr("127.0.0.1") || addr.Port() < 1024 {
		t.Fatal("service listened on a nonprivate address")
	}
	return child
}

func (c *serviceChild) stop(t *testing.T) {
	t.Helper()
	if c.cmd.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("failed to signal owned child")
	}
	rest, err := io.ReadAll(io.LimitReader(c.pipe, 1024))
	waitErr := c.cmd.Wait()
	c.waited = true
	if err != nil || waitErr != nil || c.stderr.Len() != 0 || len(rest) != 0 {
		t.Fatal("service failed clean shutdown")
	}
	dial, err := net.DialTimeout("tcp4", c.receipt.Endpoint, 250*time.Millisecond)
	if err == nil {
		_ = dial.Close()
		t.Fatal("listener survived process termination")
	}
}

func serviceRequest(t *testing.T, c *serviceChild, method, path string, key []byte, status int, body string) {
	t.Helper()
	client := &http.Client{
		Timeout:       3 * time.Second,
		Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(method, "http://"+c.receipt.Endpoint+path, nil)
	if err != nil {
		t.Fatal("could not construct local request")
	}
	if len(key) != 0 {
		req.Header.Set("Authorization", "Bearer "+string(key))
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("local exchange failed")
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(io.LimitReader(resp.Body, 513))
	want := body
	if method == http.MethodHead {
		want = ""
	}
	if err != nil || resp.StatusCode != status || string(got) != want ||
		resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Authorization") != "" {
		t.Fatal("incorrect private response")
	}
	if status == http.StatusOK && (resp.ContentLength != int64(len(body)) ||
		resp.Header.Get("X-Noust-Tree-SHA256") != c.receipt.SHA256 ||
		resp.Header.Get("Content-Disposition") != "attachment; filename=\"index.bin\"") {
		t.Fatal("incorrect pinned response metadata")
	}
}

func descriptorFlags(t *testing.T, fd uintptr) uintptr {
	t.Helper()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFL, 0)
	if errno != 0 {
		t.Fatal("supervisor descriptor was affected")
	}
	return flags
}

func rejectService(t *testing.T, bin, home string, args []string, descriptor string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=", "HOME=" + home}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	var r, w *os.File
	var inherited *os.File
	var flags, rawFD uintptr
	if descriptor == "file" || descriptor == "ready-file" {
		path := filepath.Join(home, "must-remain-empty-"+descriptor)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal("regular descriptor fixture")
		}
		defer f.Close()
		if descriptor == "file" {
			inherited = f
		} else {
			cmd.Stdout = f
		}
		t.Cleanup(func() {
			info, err := os.Stat(path)
			if err != nil || info.Size() != 0 {
				t.Error("service wrote to an unauthorized regular file")
			}
		})
	}
	switch descriptor {
	case "pipe", "read-end", "wrong-mode", "stdout-alias", "stderr-alias", "ready-file":
		var err error
		r, w, err = os.Pipe()
		if err != nil {
			t.Fatal("pipe")
		}
		defer r.Close()
		defer w.Close()
		inherited = w
		switch descriptor {
		case "read-end":
			inherited = r
		case "wrong-mode":
			if w.Chmod(0640) != nil {
				t.Fatal("unsafe mode fixture")
			}
		case "stdout-alias":
			cmd.Stdout = w
		case "stderr-alias":
			cmd.Stderr = w
		}
	}
	if inherited != nil {
		rawFD = inherited.Fd()
		if syscall.SetNonblock(int(rawFD), false) != nil {
			t.Fatal("blocking supervisor fixture")
		}
		flags = descriptorFlags(t, rawFD)
		cmd.ExtraFiles = []*os.File{inherited}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("negative case could not start")
	}
	err := cmd.Wait()
	if err == nil || cmd.ProcessState.ExitCode() != 1 || ctx.Err() != nil || out.Len() != 0 {
		t.Fatal("invalid service emitted readiness or hung")
	}
	if inherited != nil && descriptorFlags(t, rawFD) != flags {
		t.Fatal("refused startup changed shared descriptor flags")
	}
	wantErr := "Private static service failed. Check the pins, inherited anonymous pipe and loopback access as an ordinary Linux user.\n"
	if r != nil {
		_ = w.Close()
		raw, err := io.ReadAll(io.LimitReader(r, 512))
		want := ""
		if descriptor == "stderr-alias" {
			want = wantErr
			wantErr = ""
		}
		if err != nil || string(raw) != want {
			t.Fatal("invalid service disclosed a credential or closed stderr prematurely")
		}
	}
	if stderr.String() != wantErr {
		t.Fatal("invalid service wrote unexpected output to stderr")
	}
}

func blockedServiceReady(t *testing.T, bin, home string, args []string) {
	t.Helper()
	fd := make([]int, 2)
	if err := syscall.Pipe2(fd, syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		t.Fatal("ready pipe")
	}
	outR, outW := os.NewFile(uintptr(fd[0]), "supervisor stdout reader"), os.NewFile(uintptr(fd[1]), "supervisor stdout writer")
	defer outR.Close()
	defer outW.Close()
	block := bytes.Repeat([]byte{'@'}, 4096)
	var size int
	for size < 1<<20 {
		n, err := syscall.Write(fd[1], block)
		if err == syscall.EAGAIN {
			break
		}
		if err != nil || n <= 0 {
			t.Fatal("fill stdout pipe")
		}
		size += n
	}
	if size == 0 || size >= 1<<20 || syscall.SetNonblock(fd[1], false) != nil {
		t.Fatal("full supervisor pipe fixture")
	}
	flags := descriptorFlags(t, uintptr(fd[1]))
	capR, capW, err := os.Pipe()
	if err != nil {
		t.Fatal("private capability pipe")
	}
	defer capR.Close()
	defer capW.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=", "HOME=" + home}
	cmd.Stdout = outW
	cmd.ExtraFiles = []*os.File{capW}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if cmd.Start() != nil {
		t.Fatal("start test service")
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	_ = capW.Close()
	if capR.SetReadDeadline(time.Now().Add(4*time.Second)) != nil {
		t.Fatal("cap deadline")
	}
	// The valid private pipe may receive the capability after the exact
	// HTTP probe. A full ready pipe cannot then postpone SIGTERM handling.
	capability, err := io.ReadAll(io.LimitReader(capR, 66))
	defer clear(capability)
	if err != nil || len(capability) != 65 || capability[64] != '\n' {
		t.Fatal("never reached readiness notification step")
	}
	term := time.Now()
	if cmd.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("send TERM to owned child")
	}
	err = cmd.Wait()
	waited = true
	if err == nil || cmd.ProcessState.ExitCode() != 1 || ctx.Err() != nil || time.Since(term) > 2*time.Second {
		t.Fatal("full supervisor output prevented prompt cancellation")
	}
	if descriptorFlags(t, uintptr(fd[1])) != flags {
		t.Fatal("service changed inherited stdout flags")
	}
	_ = outW.Close()
	got, err := io.ReadAll(io.LimitReader(outR, int64(size)+1))
	if err != nil || !bytes.Equal(got, bytes.Repeat([]byte{'@'}, size)) ||
		bytes.Contains(stderr.Bytes(), capability[:64]) || stderr.Len() == 0 {
		t.Fatal("blocked readiness changed supervisor output or disclosed a credential")
	}
}

func TestStaticServiceNativeProcess(t *testing.T) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		t.Skip("ordinary user required")
	}
	bin := serviceBin(t)
	ctx := context.Background()
	home := t.TempDir()
	root := filepath.Join(home, "release")
	src := filepath.Join(home, "source")
	if os.Chmod(home, 0700) != nil || os.Mkdir(src, 0700) != nil {
		t.Fatal("private fixture")
	}
	localCommand(t, ctx, 0, "release", "init", "--root", root)
	const body = "PRIVATE inert static service fixture\n"
	index := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	tree := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("noust-static-v1\x00Findex.html\x00%d\x00%s", len(body), body))))
	if os.WriteFile(filepath.Join(src, "index.html"), []byte(body), 0600) != nil {
		t.Fatal("fixture bytes")
	}
	workspace := release.PrivateWorkspace{Root: root}
	var pin release.Pin
	if json.Unmarshal(localCommand(t, ctx, 0, "release", "review-local", "--root", root, "--source", src), &pin) != nil ||
		pin.SHA256 != tree || pin.IndexSHA256 != index {
		t.Fatal("fixture review")
	}
	proof, err := workspace.Publish(ctx, release.Source{Dir: src}, pin)
	if err != nil || !proof.Changed || proof.Current == "" {
		t.Fatal("fixture activation")
	}
	args := []string{"release", "serve-local", "--root", root, "--current", proof.Current, "--sha256", tree,
		"--index-sha256", index, "--bind", "127.0.0.1:0", "--cap-fd", "3"}
	before := siteFingerprint(t, root)
	for _, descriptor := range []string{"missing", "file", "ready-file", "read-end", "wrong-mode", "stdout-alias", "stderr-alias"} {
		rejectService(t, bin, home, args, descriptor)
	}
	blockedServiceReady(t, bin, home, args)
	for _, at := range []int{7, 9} {
		bad := slices.Clone(args)
		bad[at] = strings.Repeat("0", 64)
		rejectService(t, bin, home, bad, "pipe")
	}
	first := startService(t, bin, home, args)
	expect := serviceReceipt{Status: "ready", LocalOnly: true, Endpoint: first.receipt.Endpoint,
		Current: proof.Current, SHA256: tree, IndexSHA256: index, IndexBytes: int64(len(body))}
	if first.receipt != expect {
		t.Fatal("wrong readiness pins")
	}
	serviceRequest(t, first, http.MethodGet, "/", nil, http.StatusForbidden, "")
	serviceRequest(t, first, http.MethodGet, "/", first.token, http.StatusOK, body)
	serviceRequest(t, first, http.MethodHead, "/index.html", first.token, http.StatusOK, body)
	serviceRequest(t, first, http.MethodGet, "/index.html", first.token, http.StatusOK, body)
	serviceRequest(t, first, http.MethodGet, "/other", first.token, http.StatusForbidden, "")
	first.stop(t)

	second := startService(t, bin, home, args)
	expect.Endpoint = second.receipt.Endpoint
	if second.receipt != expect || bytes.Equal(first.token, second.token) {
		t.Fatal("re-exec changed selection or retained capability")
	}
	serviceRequest(t, second, http.MethodGet, "/", first.token, http.StatusForbidden, "")
	serviceRequest(t, second, http.MethodGet, "/", second.token, http.StatusOK, body)
	second.stop(t)
	if siteFingerprint(t, root) != before {
		t.Fatal("daemon changed the release workspace")
	}

	// Unfinished switch marker is a synthetic interruption indicator, not
	// forged evidence of a valid journal. Serve must not read past it or repair it.
	marker := filepath.Join(root, ".switch-journal")
	if os.WriteFile(marker, []byte("private test marker\n"), 0600) != nil {
		t.Fatal("write fixture marker")
	}
	pending := siteFingerprint(t, root)
	rejectService(t, bin, home, args, "pipe")
	if siteFingerprint(t, root) != pending || os.Remove(marker) != nil {
		t.Fatal("daemon changed pending switch")
	}
	path := filepath.Join(root, "releases", proof.Current, "index.html")
	if os.WriteFile(path, []byte(strings.Repeat("x", len(body))), 0600) != nil {
		t.Fatal("change synthetic index")
	}
	tampered := siteFingerprint(t, root)
	rejectService(t, bin, home, args, "pipe")
	if siteFingerprint(t, root) != tampered {
		t.Fatal("daemon changed tampered tree")
	}
	t.Log("verified empty-PATH GO readiness, GET/HEAD, graceful TERM and pinned re-exec; unsafe pipes and blocked READY fail without leaking credentials")
}
