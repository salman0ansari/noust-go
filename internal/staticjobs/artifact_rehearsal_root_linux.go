// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package staticjobs

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/jobqueue"
	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
	"github.com/salman0ansari/noust-go/internal/staticbuild"
)

const (
	artifactMarker = ".noust-artifact-fixture-v1"
	artifactRecord = "plan.json"
	maxPlanBytes   = 8 << 10
)

type artifactRoot struct {
	name        string
	parent, dir *os.File
	plan        ArtifactPlan
	scope       string
	marker      string
}

func artifactChild(p *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", p.Fd(), name)
}

func sampleName(i int) string { return fmt.Sprintf("sample-%02d", i+1) }

func ownDir(i os.FileInfo) bool {
	return i.Mode() == os.ModeDir|0700 && i.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func artifactDir(parent *os.File, name string) (*os.File, error) {
	path := artifactChild(parent, name)
	i, err := os.Lstat(path)
	if err != nil || !ownDir(i) {
		return nil, ErrFixture
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrFixture
	}
	j, err := f.Stat()
	p, pe := parent.Stat()
	if err != nil || pe != nil || !ownDir(j) || !os.SameFile(i, j) ||
		p.Sys().(*syscall.Stat_t).Dev != j.Sys().(*syscall.Stat_t).Dev {
		f.Close()
		return nil, ErrFixture
	}
	return f, nil
}

func outsideSealedRoot(name string) bool {
	for d := filepath.Dir(name); d != "/"; d = filepath.Dir(d) {
		for _, marker := range []string{artifactMarker, ".noust-deploy-fixture-v1"} {
			if _, err := os.Lstat(filepath.Join(d, marker)); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
	}
	return true
}

func (r *artifactRoot) named() bool {
	if !artifactTarget(r.name) || !outsideSealedRoot(r.name) {
		return false
	}
	p, err := protectedpath.OpenParent(r.name)
	if err != nil {
		return false
	}
	defer p.Close()
	a, pa := p.Stat()
	b, pb := r.parent.Stat()
	held, hd := r.dir.Stat()
	named, nd := os.Lstat(artifactChild(p, filepath.Base(r.name)))
	return pa == nil && pb == nil && hd == nil && nd == nil && ownDir(named) &&
		os.SameFile(held, named) && os.SameFile(a, b)
}

func (r *artifactRoot) setScope(nonce string) error {
	if !staticbuild.ValidDigest(nonce) || !r.named() {
		return ErrFixture
	}
	i, err := r.dir.Stat()
	if err != nil {
		return ErrFixture
	}
	meta := i.Sys().(*syscall.Stat_t)
	r.scope = artifactDigest("noust/reviewed-artifact-fixture-scope/v1",
		[]byte(fmt.Sprintf("%d:%d:%d\x00%s\x00%s", meta.Uid, meta.Dev, meta.Ino, r.plan.Review, nonce)))
	r.marker = "NAF1 " + nonce + " " + r.scope + "\n"
	return nil
}

// Neither init nor open ever adopts an existing unsealed root. Initialization
// already holds the exact destination parent from the freshly checked plan.
func createArtifactRoot(name string, c *capturedExercise) (*artifactRoot, error) {
	parent := c.parent
	got, err := destination(parent, name)
	if err != nil || got != c.plan.Destination || !outsideSealedRoot(name) ||
		os.Mkdir(artifactChild(parent, filepath.Base(name)), 0700) != nil {
		return nil, ErrFixture
	}
	r, err := holdArtifactRoot(name, parent)
	if err != nil {
		return nil, err
	}
	c.parent = nil // root now owns the parent descriptor
	r.plan = c.plan
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil || r.setScope(hex.EncodeToString(nonce[:])) != nil {
		r.close()
		return nil, ErrFixture
	}
	return r, nil
}

func holdArtifactRoot(name string, parent *os.File) (*artifactRoot, error) {
	dir, err := artifactDir(parent, filepath.Base(name))
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		dir.Close()
		return nil, ErrFixture
	}
	r := &artifactRoot{name: name, parent: parent, dir: dir}
	if !r.named() {
		dir.Close()
		return nil, ErrFixture
	}
	return r, nil
}

func openArtifactRoot(name string) (*artifactRoot, error) {
	if !artifactTarget(name) {
		return nil, ErrFixture
	}
	p, err := protectedpath.OpenParent(name)
	if err != nil {
		return nil, ErrFixture
	}
	r, err := holdArtifactRoot(name, p)
	if err != nil {
		p.Close()
		return nil, err
	}
	if err := r.check(); err != nil {
		r.close()
		return nil, err
	}
	return r, nil
}

func (r *artifactRoot) close() {
	r.dir.Close()
	r.parent.Close()
}

func putArtifactRecord(root *os.File, name string, b []byte) error {
	f, err := os.OpenFile(artifactChild(root, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0400)
	if err != nil {
		return ErrFixture
	}
	n, err := f.Write(b)
	sync := f.Sync()
	closeErr := f.Close()
	if len(b) != n || err != nil || sync != nil || closeErr != nil {
		return ErrFixture
	}
	return nil
}

func readArtifactRecord(root *os.File, name string, max int) ([]byte, error) {
	p := artifactChild(root, name)
	i, err := os.Lstat(p)
	if err != nil || i.Mode() != 0400 || i.Size() < 1 || i.Size() > int64(max) {
		return nil, ErrFixture
	}
	m := i.Sys().(*syscall.Stat_t)
	if m.Uid != uint32(os.Geteuid()) || m.Nlink != 1 {
		return nil, ErrFixture
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrFixture
	}
	defer f.Close()
	j, err := f.Stat()
	if err != nil || !os.SameFile(i, j) || j.Mode() != 0400 || j.Sys().(*syscall.Stat_t).Ctim != m.Ctim {
		return nil, ErrFixture
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	k, ke := os.Lstat(p)
	if err != nil || ke != nil || len(b) > max || int64(len(b)) != i.Size() ||
		!os.SameFile(k, i) || k.Mode() != 0400 || k.Sys().(*syscall.Stat_t).Ctim != m.Ctim {
		return nil, ErrFixture
	}
	return b, nil
}

func (r *artifactRoot) publish() error {
	if !r.named() || !staticbuild.ValidDigest(r.scope) {
		return ErrFixture
	}
	b, _ := json.Marshal(r.plan)
	if putArtifactRecord(r.dir, artifactRecord, append(b, '\n')) != nil ||
		putArtifactRecord(r.dir, artifactMarker, []byte(r.marker)) != nil ||
		r.dir.Sync() != nil || r.parent.Sync() != nil {
		return ErrFixture
	}
	return r.check()
}

func (r *artifactRoot) check() error {
	if !r.named() {
		return ErrFixture
	}
	raw, err := readArtifactRecord(r.dir, artifactRecord, maxPlanBytes)
	var p ArtifactPlan
	if err != nil || json.Unmarshal(raw, &p) != nil {
		return ErrFixture
	}
	if _, err := p.validate(); err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	dest, err := destination(r.parent, r.name)
	if err != nil || dest != p.Destination || !bytes.Equal(append(b, '\n'), raw) ||
		r.plan.Review != "" && p.Review != r.plan.Review {
		return ErrFixture
	}
	r.plan = p
	m, err := readArtifactRecord(r.dir, artifactMarker, 140)
	parts := strings.Split(strings.TrimSuffix(string(m), "\n"), " ")
	if err != nil || len(parts) != 3 || parts[0] != "NAF1" ||
		r.setScope(parts[1]) != nil || string(m) != r.marker {
		return ErrFixture
	}
	// Optional inert input copies are never consulted by Inspect or
	// Recover; their absence does not unseal the installed pair.
	dir, err := artifactDir(r.dir, ".")
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(7)
	if err != nil && !errors.Is(err, io.EOF) || len(names) > 4+len(p.Steps) {
		return ErrFixture
	}
	q, w := false, false
	for _, n := range names {
		switch n {
		case artifactMarker, artifactRecord:
			continue
		case "ledger":
			q = true
		case "workspace":
			w = true
		default:
			valid := false
			for i := range p.Steps {
				valid = valid || n == sampleName(i)
			}
			if !valid {
				return ErrFixture
			}
		}
		v, err := artifactDir(r.dir, n)
		if err != nil {
			return err
		}
		v.Close()
	}
	if !q || !w {
		return ErrFixture
	}
	return nil
}

func (r *artifactRoot) fixture() (Fixture, error) {
	if !r.named() {
		return Fixture{}, ErrFixture
	}
	return BindTimedFixture(Fixture{
		Ledger: filepath.Join(r.name, "ledger"), Workspace: release.PrivateWorkspace{Root: filepath.Join(r.name, "workspace")},
		Owner: jobqueue.Owner{ProjectID: 1, EnvironmentID: 1}, Domain: artifactDomain,
	}, r.dir, r.scope)
}
