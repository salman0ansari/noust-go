// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticjobs"
)

const (
	rootMarker  = ".noust-deploy-fixture-v1"
	markerBytes = len("NDF1 ") + 64 + 1 + 64 + 1
)

var (
	rootBase = regexp.MustCompile(`^noust-deploy-fixture-[a-z0-9][a-z0-9-]{0,31}$`)
	errRoot  = errors.New("expected an exact disposable fixture under a private /tmp parent")
	errBusy  = errors.New("the disposable fixture is busy")
)

type sample struct{ html, tree, index string }

// Fixed harmless bytes. Digests were derived independently from the
// release frame "noust-static-v1\0Findex.html\0<length>\0<bytes>".
var samples = map[string]sample{
	"alpha": {"<!doctype html>\n<title>Offline sample A</title>\n<h1>Noust fixture A</h1>\n",
		"8d373c20a548f9e32e66a4abf6e4cef5d61bee9f36ba50d7bf53158081f2cd79",
		"1f2890d40704165d0ec178d8c47f38660cd83980e470c8089c47b040368f37ad"},
	"beta": {"<!doctype html>\n<title>Offline sample B</title>\n<h1>Noust fixture B</h1>\n",
		"3f033c306f5930f7f5e653b89f252d0b783efd580523b89f3c78bbf7c7b96d9a",
		"a73812436452829efb70d5b329cb88bb87846155773adc9cf34f4bd2367ebe33"},
}

type labRoot struct {
	name        string
	parent, dir *os.File
	marker      string
	seal        string
}

func permittedRoot(name string) bool {
	return len(name) < 1024 && filepath.IsAbs(name) && filepath.Clean(name) == name &&
		rootBase.MatchString(filepath.Base(name))
}

func child(parent *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", parent.Fd(), name)
}

func openDirectory(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errRoot
	}
	info, err := f.Stat()
	if err != nil || !privateDirectory(info) {
		f.Close()
		return nil, errRoot
	}
	return f, nil
}

func privateDirectory(fi os.FileInfo) bool {
	return fi.Mode() == os.ModeDir|0700 && fi.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Parent fences are checked at the adapter boundary; putting the outer
// marker on protectedpath's inner denylist would also exclude our own
// explicitly paired ledger and workspace grandchildren.
func outsideFixture(name string) bool {
	for p := filepath.Dir(name); p != "/"; p = filepath.Dir(p) {
		if rootBase.MatchString(filepath.Base(p)) {
			return false
		}
		if _, err := os.Lstat(filepath.Join(p, rootMarker)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func holdRoot(name string, seed bool) (*labRoot, error) {
	if !permittedRoot(name) || !outsideFixture(name) {
		return nil, errRoot
	}
	parent, err := protectedpath.OpenParent(name)
	if err != nil {
		return nil, errRoot
	}
	r := &labRoot{name: name, parent: parent}
	keep := false
	defer func() {
		if !keep {
			r.Close()
		}
	}()
	relative := child(parent, filepath.Base(name))
	if seed && os.Mkdir(relative, 0700) != nil {
		return nil, errRoot
	}
	r.dir, err = openDirectory(relative)
	if err != nil {
		return nil, errRoot
	}
	if syscall.Flock(int(r.dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, errBusy
	}
	info, err := r.dir.Stat()
	if err != nil {
		return nil, errRoot
	}
	var nonce string
	if seed {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, errRoot
		}
		nonce = hex.EncodeToString(raw[:])
	} else {
		raw, ok := readFile(r.dir, rootMarker, markerBytes, 0400)
		parts := strings.Split(strings.TrimSuffix(raw, "\n"), " ")
		if !ok || len(parts) != 3 || parts[0] != "NDF1" {
			return nil, errRoot
		}
		key, err := hex.DecodeString(parts[1])
		if err != nil || len(key) != 32 || hex.EncodeToString(key) != parts[1] {
			return nil, errRoot
		}
		nonce = parts[1]
	}
	st := info.Sys().(*syscall.Stat_t)
	tag := sha256.Sum256([]byte(fmt.Sprintf("noust/disposable-deploy/v1\x00%s\x00%d:%d:%d\x00%s", name, st.Uid, st.Dev, st.Ino, nonce)))
	r.seal = hex.EncodeToString(tag[:])
	r.marker = "NDF1 " + nonce + " " + r.seal + "\n"
	if !r.named() || !seed && r.check() != nil {
		return nil, errRoot
	}
	keep = true
	return r, nil
}

func (r *labRoot) Close() {
	if r.dir != nil {
		_ = r.dir.Close()
	}
	_ = r.parent.Close()
}

func (r *labRoot) named() bool {
	parent, err := protectedpath.OpenParent(r.name)
	if err != nil {
		return false
	}
	defer parent.Close()
	named, er := os.Lstat(child(parent, filepath.Base(r.name)))
	held, eh := r.dir.Stat()
	return er == nil && eh == nil && privateDirectory(named) && os.SameFile(named, held) && outsideFixture(r.name)
}

func (r *labRoot) fixture() (staticjobs.Fixture, error) {
	if !r.named() {
		return staticjobs.Fixture{}, errRoot
	}
	return staticjobs.BindTimedFixture(staticjobs.Fixture{
		Ledger: filepath.Join(r.name, "ledger"), Workspace: release.PrivateWorkspace{Root: filepath.Join(r.name, "workspace")},
		Owner: jobqueue.Owner{ProjectID: 1, EnvironmentID: 1}, Domain: domain,
	}, r.dir, r.seal)
}

func putFile(dir *os.File, name, body string, mode os.FileMode) error {
	f, err := os.OpenFile(child(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return errRoot
	}
	n, writeErr := io.WriteString(f, body)
	syncErr := f.Sync()
	closeErr := f.Close()
	if n != len(body) || writeErr != nil || syncErr != nil || closeErr != nil {
		return errRoot
	}
	return nil
}

func sameFile(dir *os.File, name, want string, mode os.FileMode) bool {
	b, ok := readFile(dir, name, len(want), mode)
	return ok && b == want
}

func readFile(dir *os.File, name string, size int, mode os.FileMode) (string, bool) {
	f, err := os.OpenFile(child(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode() != mode || info.Size() != int64(size) {
		return "", false
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return "", false
	}
	got, err := io.ReadAll(io.LimitReader(f, int64(size+1)))
	return string(got), err == nil && len(got) == size
}

func (r *labRoot) createSources() error {
	for _, name := range []string{"alpha", "beta"} {
		path := child(r.dir, "sample-"+name)
		if !r.named() || os.Mkdir(path, 0700) != nil {
			return errRoot
		}
		f, err := openDirectory(path)
		if err != nil {
			return err
		}
		w, syncErr := putFile(f, "index.html", samples[name].html, 0600), f.Sync()
		f.Close()
		if w != nil || syncErr != nil {
			return errRoot
		}
	}
	return nil
}

func (r *labRoot) publishMarker() error {
	if !r.named() || putFile(r.dir, rootMarker, r.marker, 0400) != nil ||
		r.dir.Sync() != nil || r.parent.Sync() != nil {
		return errRoot
	}
	return r.check()
}

func (r *labRoot) check() error {
	if !r.named() || !sameFile(r.dir, rootMarker, r.marker, 0400) {
		return errRoot
	}
	f, err := openDirectory(child(r.dir, "."))
	if err != nil {
		return errRoot
	}
	defer f.Close()
	names, err := f.Readdirnames(6)
	if err != nil && err != io.EOF || len(names) != 5 {
		return errRoot
	}
	for _, n := range names {
		switch n {
		case rootMarker:
		case "ledger", "workspace", "sample-alpha", "sample-beta":
			fi, err := os.Lstat(child(r.dir, n))
			if err != nil || !privateDirectory(fi) {
				return errRoot
			}
		default:
			return errRoot
		}
	}
	return nil
}

func (r *labRoot) source(name string) (release.Source, error) {
	payload, ok := samples[name]
	if !ok || r.check() != nil {
		return release.Source{}, errRoot
	}
	label := "sample-" + name
	f, err := openDirectory(child(r.dir, label))
	if err != nil {
		return release.Source{}, errRoot
	}
	defer f.Close()
	names, err := f.Readdirnames(2)
	if err != nil && err != io.EOF || len(names) != 1 || names[0] != "index.html" ||
		!sameFile(f, "index.html", payload.html, 0600) {
		return release.Source{}, errRoot
	}
	return release.Source{Dir: filepath.Join(r.name, label)}, nil
}
