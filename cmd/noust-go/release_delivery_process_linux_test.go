// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const nativeDeliveryDomain = "delivery.example.test"

var nativeDeliveryReleaseID = regexp.MustCompile("^[0-9]{8}-[0-9]{6}-([a-f0-9]{7}|nogit)(-[1-9][0-9]*)?$")

// This fixture is three inert docroot images. Hashes were independently
// computed from the ordered NUL-framed static-tree records, not the CLI.
type nativeDeliverySite struct {
	tag, tree, index string
}

var nativeDeliveryA = nativeDeliverySite{"A", "f21dcd1bf56271a4b1b6843c9beb6ce2f876c65db80f096950d9a1b7f81994f4", "d9d16fc4c20cdf0212245176ae7e8721720cc91717a2c88ee8f0cee182b07ea2"}
var nativeDeliveryB = nativeDeliverySite{"B", "b574ccb8ee193fd25395536e17bcd45054c7c7de8fa5cfc222def9c4c13a13f0", "f11a6c9c85e1d0865fc518b33fc77ddc9a8b768f6039edeaebf23cc644f05416"}
var nativeDeliveryC = nativeDeliverySite{"C", "e9d546327489af972bbbd6654327096c55320b3ca443d721e2e32c75830f32a4", "dfe27b09fd6413514e69c8394bd71cbb54726d9288edd4b8b587f4750f1ec250"}

func (s nativeDeliverySite) bodies() map[string][]byte {
	return map[string][]byte{
		"assets/empty.bin": {},
		"assets/note.txt":  []byte("fixture static body " + s.tag + "\n"),
		"index.html":       []byte("<!doctype html><title>Delivery " + s.tag + "</title><p>Fixture " + s.tag + "</p>\n"),
	}
}

func (s nativeDeliverySite) prepare(t *testing.T, source string) {
	t.Helper()
	nativeStaticMust(t, os.MkdirAll(filepath.Join(source, "assets"), 0700))
	for path, body := range s.bodies() {
		nativeStaticMust(t, os.WriteFile(filepath.Join(source, filepath.FromSlash(path)), body, 0600))
	}
	if len(s.bodies()["index.html"]) != 57 || nativeStaticHash(s.bodies()["index.html"]) != s.index {
		t.Fatal("independent fixture index pin differs")
	}
}

// Captures only the fixed test-owned lab: no file outside it is followed.
// It supports exact byte/link/safe-mode no-effect comparisons only when the
// foreground process has acknowledged an operation and is waiting for input.
type nativeDeliveryEntry struct {
	mode fs.FileMode
	size int64
	data string
}

func nativeDeliveryImage(t *testing.T, root string) map[string]nativeDeliveryEntry {
	t.Helper()
	out := map[string]nativeDeliveryEntry{}
	nativeStaticMust(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if len(out) >= 64 {
			return errors.New("unexpected growing delivery fixture")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := nativeDeliveryEntry{mode: info.Mode()}
		switch {
		case info.IsDir():
		case info.Mode()&os.ModeSymlink != 0 && rel == "workspace/current":
			entry.data, err = os.Readlink(path)
		case info.Mode().IsRegular() && info.Size() >= 0 && info.Size() <= 256<<10:
			st := info.Sys().(*syscall.Stat_t)
			if st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) {
				return errors.New("unexpected non-owned delivery file")
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if int64(len(raw)) != info.Size() {
				return errors.New("unstable delivery fixture")
			}
			entry.size, entry.data = info.Size(), nativeStaticHash(raw)
		default:
			return errors.New("unexpected fixture entry")
		}
		out[rel] = entry
		return err
	}))
	return out
}

func nativeDeliverySelected(t *testing.T, root, id string, site nativeDeliverySite) {
	t.Helper()
	link := filepath.Join(root, "current")
	if id == "" {
		if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected real selection before approval")
		}
		return
	}
	if !nativeDeliveryReleaseID.MatchString(id) {
		t.Fatal("unexpected selected release identifier")
	}
	target, err := os.Readlink(link)
	nativeStaticMust(t, err)
	if target != "releases/"+id {
		t.Fatal("actual relative selected release differs")
	}
	files := site.bodies()
	release := filepath.Join(root, "releases", id)
	check := map[string]bool{}
	nativeStaticMust(t, filepath.WalkDir(release, func(path string, dir fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(release, path)
		if err != nil {
			return err
		}
		info, err := dir.Info()
		if err != nil {
			return err
		}
		if rel == "." || rel == "assets" {
			if !info.IsDir() || info.Mode().Perm() != 0700 {
				return errors.New("unexpected selected directory")
			}
			return nil
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return errors.New("unexpected selected leaf")
		}
		if rel == ".noust-checkpoint" {
			return nil // internal sealed metadata, not artifact content
		}
		body, ok := files[rel]
		if !ok || info.Size() != int64(len(body)) {
			return errors.New("unexpected selected body size or path")
		}
		raw, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(body, raw) {
			return errors.New("selected file differs from independent fixture")
		}
		check[rel] = true
		return nil
	}))
	if len(check) != len(files) {
		t.Fatal("missing selected artifact byte")
	}
}

// An abandoned candidate must not leave even a historical successful
// activation receipt. Read exact names and tree pins from our private root;
// do not load or derive the workspace seal key.
func nativeDeliveryReceipts(t *testing.T, workspace string, want map[string]string) {
	t.Helper()
	root := filepath.Join(workspace, "served")
	entries, err := os.ReadDir(root)
	nativeStaticMust(t, err)
	if len(entries) != len(want) {
		t.Fatal("unexpected successful-activation receipt count")
	}
	for _, entry := range entries {
		name := entry.Name()
		pin, known := want[name]
		info, err := entry.Info()
		nativeStaticMust(t, err)
		if !known || !nativeDeliveryReleaseID.MatchString(name) || !info.Mode().IsRegular() ||
			info.Mode().Perm() != 0600 || info.Size() != 130 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			t.Fatal("unexpected historical successful-activation receipt")
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		nativeStaticMust(t, err)
		pieces := strings.Split(string(data), "\n")
		if len(pieces) != 3 || pieces[0] != pin || len(pieces[1]) != 64 || pieces[2] != "" {
			t.Fatal("historical successful-activation receipt has wrong tree pin")
		}
	}
}

type nativeDeliveryDiagnostics struct{ count int64 }

func (d *nativeDeliveryDiagnostics) Write(b []byte) (int, error) {
	d.count += int64(len(b))
	return len(b), nil
}

type nativeDeliveryProcess struct {
	cmd           *exec.Cmd
	input, output *os.File
	out           *bufio.Reader
	stderr        nativeDeliveryDiagnostics
	cancel        context.CancelFunc
	waited        bool
	seq           uint64
}

func nativeDeliveryLaunch(t *testing.T, bin, home string, args ...string) *nativeDeliveryProcess {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	p := &nativeDeliveryProcess{cancel: cancel}
	t.Cleanup(cancel)
	p.cmd = exec.CommandContext(ctx, bin, append([]string{"delivery"}, args...)...)
	p.cmd.Dir = home
	p.cmd.Env = []string{"PATH=", "HOME=" + home, "LC_ALL=C", "TZ=UTC", "TMPDIR=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"NOUST_DATA_DIR=" + filepath.Join(home, "noust-data")}
	in, err := p.cmd.StdinPipe()
	nativeStaticMust(t, err)
	p.input = in.(*os.File)
	t.Cleanup(func() { _ = p.input.Close() })
	out, err := p.cmd.StdoutPipe()
	nativeStaticMust(t, err)
	p.output = out.(*os.File)
	t.Cleanup(func() { _ = p.output.Close() })
	p.out = bufio.NewReaderSize(out, 4096)
	p.cmd.Stderr = &p.stderr
	nativeStaticMust(t, p.cmd.Start())
	t.Cleanup(func() {
		if !p.waited {
			_ = p.input.Close()
			p.cancel() // CommandContext terminates only the process it started.
			_ = p.cmd.Wait()
		}
	})
	return p
}

func (p *nativeDeliveryProcess) owned(t *testing.T, bin string) {
	t.Helper()
	want, err := os.Stat(bin)
	nativeStaticMust(t, err)
	got, err := os.Stat("/proc/" + strconv.Itoa(p.cmd.Process.Pid) + "/exe")
	nativeStaticMust(t, err)
	if !os.SameFile(want, got) {
		t.Fatal("worker is not the pinned installed Go ELF")
	}
}

func (p *nativeDeliveryProcess) frame(t *testing.T, req any) {
	t.Helper()
	raw, err := json.Marshal(req)
	nativeStaticMust(t, err)
	raw = append(raw, '\n')
	if len(raw) > 512 {
		t.Fatal("fixture request crossed bounded wire")
	}
	nativeStaticMust(t, p.input.SetWriteDeadline(time.Now().Add(3*time.Second)))
	n, err := p.input.Write(raw)
	if err != nil || n != len(raw) {
		t.Fatal("could not write complete private frame")
	}
}

func (p *nativeDeliveryProcess) line(t *testing.T, into any) {
	t.Helper()
	nativeStaticMust(t, p.output.SetReadDeadline(time.Now().Add(12*time.Second)))
	line, err := p.out.ReadSlice('\n')
	if err != nil || len(line) > 4096 || !json.Valid(line) {
		t.Fatal("no bounded JSON receipt from private worker")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	nativeStaticMust(t, dec.Decode(into))
}

func (p *nativeDeliveryProcess) finish(t *testing.T, want int) {
	t.Helper()
	_ = p.input.Close()
	nativeStaticMust(t, p.output.SetReadDeadline(time.Now().Add(12*time.Second)))
	if rest, err := p.out.ReadSlice('\n'); !errors.Is(err, io.EOF) || len(rest) != 0 {
		t.Fatal("unexpected extra private frame or owned worker did not close")
	}
	err := p.cmd.Wait()
	p.waited = true
	p.cancel()
	if want == 0 {
		if err != nil || p.stderr.count != 0 {
			t.Fatal("owned foreground worker did not exit cleanly")
		}
		return
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != want || p.stderr.count == 0 {
		t.Fatal("wrong sanitized refusal exit from owned worker")
	}
}

type nativeDeliveryRequest struct {
	Seq uint64 `json:"seq"`
	Op  string `json:"op"`
	Job string `json:"job,omitempty"`
}

type nativeDeliveryApproval struct {
	Seq    uint64 `json:"seq"`
	Op     string `json:"op"`
	Job    string `json:"job"`
	Stage  string `json:"stage"`
	Expect string `json:"expect"`
	Tree   string `json:"sha256"`
	Index  string `json:"index_sha256"`
}

type nativeDeliveryAck struct {
	Seq             *uint64 `json:"seq"`
	Op              string  `json:"op"`
	Result          string  `json:"result"`
	Local           bool    `json:"local_only"`
	Mode            string  `json:"mode"`
	State           string  `json:"state"`
	Stage           string  `json:"stage"`
	Current         *string `json:"current"`
	Tree            string  `json:"sha256"`
	Index           string  `json:"index_sha256"`
	Reason          string  `json:"reason"`
	Job             string  `json:"job"`
	Kind            string  `json:"kind"`
	Release         string  `json:"release_id"`
	Interrupted     *bool   `json:"interrupted"`
	CancelRequested *bool   `json:"cancel_requested"`
	Activating      *bool   `json:"activating"`
}

func (p *nativeDeliveryProcess) ack(t *testing.T, seq uint64, op string) nativeDeliveryAck {
	t.Helper()
	var a nativeDeliveryAck
	p.line(t, &a)
	if a.Seq == nil || *a.Seq != seq || a.Op != op || !a.Local || a.Result == "" {
		t.Fatal("wrong private delivery receipt scope, sequence, operation or result")
	}
	return a
}

func (p *nativeDeliveryProcess) call(t *testing.T, op, job string) nativeDeliveryAck {
	t.Helper()
	p.seq++
	p.frame(t, nativeDeliveryRequest{p.seq, op, job})
	return p.ack(t, p.seq, op)
}

func (p *nativeDeliveryProcess) approve(t *testing.T, job, stage, current, tree, index string) nativeDeliveryAck {
	t.Helper()
	p.seq++
	p.frame(t, nativeDeliveryApproval{p.seq, "approve", job, stage, current, tree, index})
	return p.ack(t, p.seq, "approve")
}

func (p *nativeDeliveryProcess) quit(t *testing.T) {
	t.Helper()
	if p.call(t, "quit", "").Result != "ok" {
		t.Fatal("owner quit did not acknowledge")
	}
	p.finish(t, 0)
}

func nativeDeliveryJob(t *testing.T, a nativeDeliveryAck, result, job, kind, stage, state string, interrupted bool) {
	t.Helper()
	if a.Result != result || a.Job != job || a.Kind != kind || a.Release != stage || a.State != state ||
		a.Interrupted == nil || *a.Interrupted != interrupted || a.CancelRequested == nil || *a.CancelRequested ||
		a.Activating == nil || *a.Activating || a.Reason != "" {
		t.Fatalf("job %s: wrong durable %s receipt, reported state %s", job, a.Op, a.State)
	}
}

func nativeDeliveryCompleted(t *testing.T, p *nativeDeliveryProcess, job, kind, stage string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		a := p.call(t, "get", job)
		switch a.State {
		case "completed":
			nativeDeliveryJob(t, a, "ok", job, kind, stage, "completed", false)
			return
		case "pending", "running":
			if a.Result != "ok" || a.Job != job || a.Kind != kind || a.Release != stage {
				t.Fatal("worker switched job identity while approving")
			}
		default:
			t.Fatalf("explicit approved delivery not completed: %s", a.State)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("approved delivery did not reach a durable terminal state")
}

type nativeDeliveryLedgerRow struct {
	Seq                                 int
	ID, Kind, Domain, Release, State    string
	Created                             int64
	Started, Finished                   sql.NullInt64
	Cancelling, Activating, Interrupted int
}

// Read only our closed lab's SQLite image, not the production store or the Go
// queue accessor which might take a lease and perform recovery. This proves
// exact persisted rows and stable terminal times independently of pipe ACKs.
func nativeDeliveryLedger(t *testing.T, root string) []nativeDeliveryLedgerRow {
	t.Helper()
	path := filepath.Join(root, "ledger", "static-jobs.sqlite3")
	fi, err := os.Lstat(path)
	nativeStaticMust(t, err)
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 || fi.Size() <= 0 || fi.Size() > 256<<10 {
		t.Fatal("unexpected private persisted ledger file")
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, err = os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("closed fixture has a database sidecar")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_query_only=1"}
	db, err := sql.Open("sqlite3", u.String())
	nativeStaticMust(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	var integrity string
	nativeStaticMust(t, db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity))
	var attempts int
	nativeStaticMust(t, db.QueryRowContext(ctx, "SELECT count(*) FROM switch_attempt").Scan(&attempts))
	if integrity != "ok" || attempts != 0 {
		t.Fatal("closed ledger integrity/attempt cleanup differs")
	}
	c, err := db.QueryContext(ctx, "SELECT seq,id,kind,domain,release_id,status,created,started,finished,cancelling,activating,interrupted FROM static_jobs ORDER BY seq")
	nativeStaticMust(t, err)
	defer c.Close()
	var results []nativeDeliveryLedgerRow
	for c.Next() {
		var x nativeDeliveryLedgerRow
		nativeStaticMust(t, c.Scan(&x.Seq, &x.ID, &x.Kind, &x.Domain, &x.Release, &x.State, &x.Created,
			&x.Started, &x.Finished, &x.Cancelling, &x.Activating, &x.Interrupted))
		if len(results) >= 4 || x.Seq != len(results)+1 || x.Domain != nativeDeliveryDomain || x.Created <= 0 ||
			x.Cancelling != 0 || x.Activating != 0 || (x.Started.Valid && x.Started.Int64 < x.Created) ||
			(x.Finished.Valid && (x.Finished.Int64 < x.Created || (x.Started.Valid && x.Finished.Int64 < x.Started.Int64))) {
			t.Fatal("unexpected persisted row identity, clocks or attempt state")
		}
		results = append(results, x)
	}
	nativeStaticMust(t, c.Err())
	nativeStaticMust(t, c.Close())
	return results
}

func nativeDeliveryPersisted(t *testing.T, row nativeDeliveryLedgerRow, id, kind, release, state string, started, finished bool, interrupted int) {
	t.Helper()
	if row.ID != id || row.Kind != kind || row.Release != release || row.State != state ||
		row.Started.Valid != started || row.Finished.Valid != finished || row.Interrupted != interrupted {
		t.Fatalf("persisted %s has wrong identity, state or terminal flags: %s", id, row.State)
	}
}

// One independent installed-ELF proof: ordinary owned local files only.
// Deliberately no live process failpoint, external application, HTTP or
// network. Foreground approvals, cancellation and normal EOF are authentic.
func TestNativeStaticDeliveryProcess(t *testing.T) {
	bin, pin := os.Getenv("NOUST_TEST_STATIC_CLI"), os.Getenv("NOUST_TEST_STATIC_CLI_SHA256")
	if bin == "" && pin == "" {
		t.Skip("provide an independently pinned installed Go ELF")
	}
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Fatal("ordinary Linux owner required for opted-in proof")
	}
	nativeStaticPinCLI(t, bin, pin)
	path, err := filepath.EvalSymlinks(bin)
	nativeStaticMust(t, err)
	fi, err := os.Lstat(bin)
	nativeStaticMust(t, err)
	if path != bin || fi.Mode() != 0500 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) ||
		fi.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatal("use the canonical immutable installed payload under the ordinary owner")
	}
	defer nativeStaticPinCLI(t, bin, pin)
	dir, err := os.MkdirTemp("/tmp", "noust-delivery-proof-")
	nativeStaticMust(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")
	nativeStaticMust(t, os.Mkdir(home, 0700))
	lab, err := os.MkdirTemp(dir, "noust-delivery-")
	nativeStaticMust(t, err)
	incoming, workspace := filepath.Join(lab, "incoming"), filepath.Join(lab, "workspace")
	base := []string{"--lab", lab, "--domain", nativeDeliveryDomain, "--project-id", "1001", "--environment-id", "1002"}
	args := func(op string, extra ...string) []string {
		return append(append([]string{op}, base...), extra...)
	}
	workArgs := func(active, tree, index string) []string {
		if active == "" {
			active = "-"
		}
		return args("work-local", "--expect", active, "--sha256", tree, "--index-sha256", index)
	}
	const a, cancelled, b, c = "c1a00001", "c1a00002", "c1a00003", "c1a00004"
	seen := map[string]bool{}
	start := func(active string, site nativeDeliverySite) (*nativeDeliveryProcess, string) {
		p := nativeDeliveryLaunch(t, bin, home, workArgs(active, site.tree, site.index)...)
		ready := p.ack(t, 0, "ready")
		p.owned(t, bin)
		if ready.Result != "ready" || ready.Mode != "work" || ready.State != "ready" || ready.Current == nil ||
			*ready.Current != active || ready.Tree != site.tree || ready.Index != site.index ||
			!nativeDeliveryReleaseID.MatchString(ready.Stage) || seen[ready.Stage] {
			t.Fatal("new producer candidate doesn't match independent stage pins/current")
		}
		seen[ready.Stage] = true
		return p, ready.Stage
	}

	nativeDeliveryA.prepare(t, incoming)
	p := nativeDeliveryLaunch(t, bin, home, args("init-local")...)
	var init struct {
		Initialized bool `json:"initialized"`
		Local       bool `json:"local_only"`
	}
	p.line(t, &init)
	p.finish(t, 0)
	if !init.Initialized || !init.Local || len(nativeDeliveryLedger(t, lab)) != 0 {
		t.Fatal("no newly initialized empty private pair")
	}
	p, stageA := start("", nativeDeliveryA)
	nativeDeliverySelected(t, workspace, "", nativeDeliveryA)
	nativeDeliveryJob(t, p.call(t, "submit", a), "queued", a, "deploy", stageA, "pending", false)
	nativeDeliverySelected(t, workspace, "", nativeDeliveryA)
	pending := nativeDeliveryImage(t, lab)
	if ack := p.approve(t, a, stageA, "", nativeDeliveryB.tree, nativeDeliveryA.index); ack.Result != "refused" || ack.Reason == "" {
		t.Fatal("wrong valid tree pin accepted as authorization")
	}
	if !reflect.DeepEqual(pending, nativeDeliveryImage(t, lab)) {
		t.Fatal("refused authorization changed persisted files")
	}
	nativeDeliveryJob(t, p.call(t, "get", a), "ok", a, "deploy", stageA, "pending", false)
	nativeDeliveryJob(t, p.approve(t, a, stageA, "", nativeDeliveryA.tree, nativeDeliveryA.index), "approved", a, "deploy", stageA, "pending", false)
	nativeDeliveryCompleted(t, p, a, "deploy", stageA)
	nativeDeliverySelected(t, workspace, stageA, nativeDeliveryA)
	nativeDeliveryReceipts(t, workspace, map[string]string{stageA: nativeDeliveryA.tree})
	p.quit(t)
	ledger := nativeDeliveryLedger(t, lab)
	if len(ledger) != 1 {
		t.Fatal("first delivery expected one durable row")
	}
	nativeDeliveryPersisted(t, ledger[0], a, "deploy", stageA, "completed", true, true, 0)
	rowA := ledger[0]

	nativeDeliveryB.prepare(t, incoming)
	inactiveB := nativeDeliveryImage(t, lab)
	p = nativeDeliveryLaunch(t, bin, home, workArgs(stageA, nativeDeliveryC.tree, nativeDeliveryB.index)...)
	p.finish(t, 1)
	if !reflect.DeepEqual(inactiveB, nativeDeliveryImage(t, lab)) {
		t.Fatal("wrong boot pin created a stage or touched live fixture state")
	}
	p, cancelledB := start(stageA, nativeDeliveryB)
	nativeDeliveryJob(t, p.call(t, "submit", cancelled), "queued", cancelled, "update", cancelledB, "pending", false)
	nativeDeliverySelected(t, workspace, stageA, nativeDeliveryA)
	nativeDeliveryJob(t, p.call(t, "cancel", cancelled), "ok", cancelled, "update", cancelledB, "cancelled", false)
	nativeDeliverySelected(t, workspace, stageA, nativeDeliveryA)
	nativeDeliveryReceipts(t, workspace, map[string]string{stageA: nativeDeliveryA.tree})
	p.quit(t)
	ledger = nativeDeliveryLedger(t, lab)
	if len(ledger) != 2 || ledger[0] != rowA {
		t.Fatal("cancelling a candidate changed the earlier completed row")
	}
	nativeDeliveryPersisted(t, ledger[1], cancelled, "update", cancelledB, "cancelled", false, true, 0)
	rowCancelled := ledger[1]

	p, stageB := start(stageA, nativeDeliveryB)
	nativeDeliveryJob(t, p.call(t, "submit", b), "queued", b, "update", stageB, "pending", false)
	nativeDeliverySelected(t, workspace, stageA, nativeDeliveryA)
	nativeDeliveryJob(t, p.approve(t, b, stageB, stageA, nativeDeliveryB.tree, nativeDeliveryB.index), "approved", b, "update", stageB, "pending", false)
	nativeDeliveryCompleted(t, p, b, "update", stageB)
	nativeDeliverySelected(t, workspace, stageB, nativeDeliveryB)
	p.quit(t)
	ledger = nativeDeliveryLedger(t, lab)
	if len(ledger) != 3 || ledger[0] != rowA || ledger[1] != rowCancelled {
		t.Fatal("fresh approved B did not preserve both earlier outcomes")
	}
	nativeDeliveryPersisted(t, ledger[2], b, "update", stageB, "completed", true, true, 0)
	rowB := ledger[2]

	nativeDeliveryC.prepare(t, incoming)
	p, stageC := start(stageB, nativeDeliveryC)
	nativeDeliveryJob(t, p.call(t, "submit", c), "queued", c, "update", stageC, "pending", false)
	p.finish(t, 0) // Actual client EOF, never any approval for C.
	nativeDeliverySelected(t, workspace, stageB, nativeDeliveryB)
	ledger = nativeDeliveryLedger(t, lab)
	if len(ledger) != 4 || ledger[0] != rowA || ledger[1] != rowCancelled || ledger[2] != rowB {
		t.Fatal("EOF changed earlier terminal jobs or lost the queued orphan")
	}
	nativeDeliveryPersisted(t, ledger[3], c, "update", stageC, "pending", false, false, 0)
	rowC := ledger[3]
	closed := nativeDeliveryImage(t, lab)
	p = nativeDeliveryLaunch(t, bin, home, workArgs(stageB, nativeDeliveryC.tree, nativeDeliveryC.index)...)
	p.finish(t, 1)
	if !reflect.DeepEqual(closed, nativeDeliveryImage(t, lab)) {
		t.Fatal("regular work implicitly recovered/claimed an unapproved orphan")
	}

	recover := func() {
		p := nativeDeliveryLaunch(t, bin, home, args("recover-local")...)
		ready := p.ack(t, 0, "ready")
		p.owned(t, bin)
		if ready.Result != "ready" || ready.Mode != "recover" || ready.State != "readonly" ||
			ready.Current == nil || *ready.Current != stageB || ready.Stage != "" ||
			ready.Tree != nativeDeliveryB.tree || ready.Index != nativeDeliveryB.index {
			t.Fatal("reopened readonly pair does not report physical B selection")
		}
		nativeDeliveryJob(t, p.call(t, "get", c), "ok", c, "update", stageC, "failed", true)
		nativeDeliveryJob(t, p.call(t, "get", b), "ok", b, "update", stageB, "completed", false)
		nativeDeliverySelected(t, workspace, stageB, nativeDeliveryB)
		p.quit(t)
	}
	recover()
	ledger = nativeDeliveryLedger(t, lab)
	if len(ledger) != 4 || ledger[0] != rowA || ledger[1] != rowCancelled || ledger[2] != rowB || ledger[3].Created != rowC.Created {
		t.Fatal("explicit recovery modified historical jobs or recreated C")
	}
	nativeDeliveryPersisted(t, ledger[3], c, "update", stageC, "failed", false, true, 1)
	final := nativeDeliveryImage(t, lab)
	recover()
	nativeDeliveryReceipts(t, workspace, map[string]string{stageA: nativeDeliveryA.tree, stageB: nativeDeliveryB.tree})
	if !reflect.DeepEqual(ledger, nativeDeliveryLedger(t, lab)) || !reflect.DeepEqual(final, nativeDeliveryImage(t, lab)) {
		t.Fatal("second recovery replayed selection or changed a terminal timestamp")
	}
}
