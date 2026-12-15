// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64) && cgo

package deliveryworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/releasesupervisor"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

const bootLimit = 30 * time.Second

type labHandle struct {
	path     string
	root     *os.File
	incoming *os.File
}

func childPath(parent *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", parent.Fd(), name)
}

func openDirectory(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errBoundary
	}
	return f, nil
}

func ordinaryUser() bool {
	return os.Getuid() != 0 && os.Geteuid() == os.Getuid() && os.Getgid() != 0 && os.Getegid() == os.Getgid()
}

func walkLab(path string) (*os.File, error) {
	if !ordinaryUser() || len(path) > 3900 || !strings.HasPrefix(path, "/tmp/") || filepath.Clean(path) != path ||
		!labName.MatchString(filepath.Base(path)) || strings.ContainsAny(path, "\x00\n\r\\") {
		return nil, errBoundary
	}
	dir, err := openDirectory("/")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(path[1:], "/")
	for i, name := range parts {
		next, err := openDirectory(childPath(dir, name))
		dir.Close()
		if err != nil {
			return nil, err
		}
		fi, err := next.Stat()
		if err != nil {
			next.Close()
			return nil, errBoundary
		}
		uid := fi.Sys().(*syscall.Stat_t).Uid
		m := fi.Mode()
		ok := m.IsDir() && m&(os.ModeSetuid|os.ModeSetgid) == 0
		if i == 0 && uid == 0 {
			ok = ok && (m&os.ModeSticky != 0 || m.Perm()&0022 == 0)
		} else {
			ok = ok && uid == uint32(os.Geteuid()) && m&(os.ModeSticky|0022) == 0
		}
		if i == len(parts)-1 {
			ok = ok && m == os.ModeDir|0700 && uid == uint32(os.Geteuid())
		}
		if !ok {
			next.Close()
			return nil, errBoundary
		}
		for _, marker := range []string{".noust-go-static-v1", ".noust-go-static-pair-v2",
			".noust-static-job-lab-v1", ".noust-static-job-lab-v2", ".noust-snapshot-v1",
			".noust-upgrade-copy-v1", ".noust-go-install-v1"} {
			if _, err := os.Lstat(childPath(next, marker)); !errors.Is(err, os.ErrNotExist) {
				next.Close()
				return nil, errBoundary
			}
		}
		dir = next
	}
	return dir, nil
}

func privateSibling(root *os.File, name string) (*os.File, error) {
	dir, err := openDirectory(childPath(root, name))
	if err != nil {
		return nil, err
	}
	fi, err := dir.Stat()
	p, perr := root.Stat()
	if err != nil || perr != nil || fi.Mode() != os.ModeDir|0700 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) ||
		fi.Sys().(*syscall.Stat_t).Dev != p.Sys().(*syscall.Stat_t).Dev {
		dir.Close()
		return nil, errBoundary
	}
	return dir, nil
}

func sameDir(a, b *os.File) bool {
	x, err := a.Stat()
	y, err2 := b.Stat()
	return err == nil && err2 == nil && os.SameFile(x, y)
}

func openLab(path string, init, inspectIncoming bool) (*labHandle, error) {
	dir, err := walkLab(path)
	if err != nil {
		return nil, err
	}
	l := &labHandle{path: path, root: dir}
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		l.close()
		return nil, errBoundary
	}
	if inspectIncoming {
		l.incoming, err = privateSibling(dir, "incoming")
		if err != nil {
			l.close()
			return nil, err
		}
	}
	if !l.matches(init) {
		l.close()
		return nil, errBoundary
	}
	return l, nil
}

func (l *labHandle) close() {
	if l.incoming != nil {
		l.incoming.Close()
	}
	l.root.Close()
}

// The outer lease is private to this harness. The existing paired queue
// and release APIs independently fence their two roots and identities.
func (l *labHandle) matches(init bool) bool {
	current, err := walkLab(l.path)
	if err != nil {
		return false
	}
	defer current.Close()
	if !sameDir(l.root, current) {
		return false
	}
	names, err := current.Readdirnames(4)
	if err != nil && err != io.EOF {
		return false
	}
	seen := map[string]bool{}
	for _, n := range names {
		switch n {
		case "incoming":
		case "ledger", "workspace":
			if init {
				return false
			}
			f, err := privateSibling(l.root, n)
			if err != nil {
				return false
			}
			f.Close()
		default:
			return false
		}
		seen[n] = true
	}
	if init {
		return len(names) == 1 && seen["incoming"] && l.matchesIncoming()
	}
	if !seen["ledger"] || !seen["workspace"] {
		return false
	}
	return l.incoming == nil || (seen["incoming"] && l.matchesIncoming())
}

func (l *labHandle) matchesIncoming() bool {
	if l.incoming == nil {
		return false
	}
	dir, err := privateSibling(l.root, "incoming")
	if err != nil {
		return false
	}
	defer dir.Close()
	return sameDir(l.incoming, dir)
}

func runLocal(ctx context.Context, c configuration, out io.Writer) error {
	if ctx == nil || ctx.Err() != nil || !ordinaryUser() {
		return errBoundary
	}
	init := c.mode == "init-local"
	recovering := c.mode == "recover-local"
	var in, reply *os.File
	if !init {
		var err error
		in, reply, err = releasesupervisor.OpenOwnedPorts(out)
		if err != nil {
			return errBoundary
		}
		defer in.Close()
		defer reply.Close()
	}
	lab, err := openLab(c.lab, init, !recovering)
	if err != nil {
		return err
	}
	defer lab.close()
	owner := jobqueue.Owner{ProjectID: c.project, EnvironmentID: c.environment}
	f := staticjobs.Fixture{Ledger: filepath.Join(c.lab, "ledger"), Workspace: release.PrivateWorkspace{Root: filepath.Join(c.lab, "workspace")}, Owner: owner, Domain: c.domain}
	boot, cancel := context.WithTimeout(ctx, bootLimit)
	defer cancel()
	if init {
		if err := staticjobs.InitPaired(boot, f); err != nil || !lab.matches(false) {
			return errBoundary
		}
		if err := json.NewEncoder(out).Encode(struct {
			Initialized bool `json:"initialized"`
			LocalOnly   bool `json:"local_only"`
		}{true, true}); err != nil {
			return errInitReport
		}
		return nil
	}
	var session *staticjobs.Session
	if recovering {
		session, err = staticjobs.OpenPaired(boot, f)
	} else {
		session, err = staticjobs.OpenPairedClean(boot, f)
	}
	if err != nil {
		return err
	}
	canClose := true
	defer func() {
		if canClose {
			_ = session.Close()
		}
	}()
	e := engine{session: session, owner: owner, domain: c.domain, phase: "ready"}
	current, err := session.Inspect(boot)
	if err != nil || !lab.matches(false) {
		return errBoundary
	}
	ready := receipt{Op: "ready", Result: "ready", LocalOnly: true, Mode: "work", State: "ready", Current: &current.Current}
	if recovering {
		e.phase = "readonly"
		ready.Mode, ready.State = "recover", "readonly"
		ready.Tree, ready.Index = current.SHA256, current.IndexSHA256
	} else {
		if current.Current != c.expect {
			return errBoundary
		}
		src := release.Source{Dir: filepath.Join(c.lab, "incoming")}
		pin, err := session.Plan(boot, src)
		if err != nil || pin.ExpectedCurrent != c.expect || pin.SHA256 != c.tree || pin.IndexSHA256 != c.index || !lab.matches(false) {
			return errBoundary
		}
		stage, err := session.StageReviewed(boot, src, pin)
		if err != nil || stage.ExpectedCurrent != c.expect || stage.SHA256 != c.tree || stage.IndexSHA256 != c.index ||
			!release.ValidCheckPins(stage.ID, stage.SHA256, stage.IndexSHA256) || !lab.matches(false) {
			return errBoundary
		}
		e.stage = stage
		ready.Stage, ready.Tree, ready.Index = stage.ID, stage.SHA256, stage.IndexSHA256
	}
	if err := writeReply(boot, reply, ready); err != nil {
		return err
	}
	cancel()
	canClose, err = e.exchange(ctx, in, reply)
	if !canClose {
		return errUncertain
	}
	// Close only once after the claimant has joined. No pending record
	// is silently settled here; explicit recover-local owns that decision.
	closeErr := session.Close()
	canClose = false
	if err != nil {
		return err
	}
	if closeErr != nil {
		return errUncertain
	}
	return nil
}
