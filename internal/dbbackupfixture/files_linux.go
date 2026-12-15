// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package dbbackupfixture

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const (
	metaName     = "metadata.json"
	receiptName  = "receipt.json"
	snapshotName = "restored.sqlite"
	seedStamp    = "20261215_120000"
	maxRecord    = 4 << 10
	sqliteHeader = "SQLite format 3\x00"
)

var (
	sourceName = regexp.MustCompile(`^noust-pg-backup-[a-z0-9][a-z0-9-]{0,39}$`)
	targetName = regexp.MustCompile(`^noust-pg-rehearsal-[a-z0-9][a-z0-9-]{0,39}$`)
)

func samplePath(root string, which *regexp.Regexp) bool {
	if len(root) > 1024 || filepath.Clean(root) != root || !strings.HasPrefix(root, "/tmp/") ||
		!which.MatchString(filepath.Base(root)) {
		return false
	}
	for p := filepath.Dir(root); p != "/"; p = filepath.Dir(p) {
		for _, prefix := range []string{"noust-pg-backup-", "noust-pg-rehearsal-", "noust-deploy-fixture-",
			"noust-artifact-fixture-", "noust-static-artifact-", "noust-static-stage-", "noust-static-reuse-"} {
			if strings.HasPrefix(filepath.Base(p), prefix) {
				return false
			}
		}
	}
	return true
}

func separate(a, b string) bool {
	return !strings.HasPrefix(a+"/", b+"/") && !strings.HasPrefix(b+"/", a+"/")
}

func fdChild(dir *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
}

func own(info os.FileInfo, dir bool) bool {
	s := info.Sys().(*syscall.Stat_t)
	if s.Uid != uint32(os.Geteuid()) {
		return false
	}
	if dir {
		return info.Mode() == os.ModeDir|0700
	}
	return info.Mode() == 0600 && s.Nlink == 1
}

func leaf(parent *os.File, name string, dir bool) (*os.File, error) {
	child := fdChild(parent, name)
	before, err := os.Lstat(child)
	if err != nil || !own(before, dir) {
		return nil, ErrRoot
	}
	mode := os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if dir {
		mode |= syscall.O_DIRECTORY
	}
	f, err := os.OpenFile(child, mode, 0)
	if err != nil {
		return nil, ErrRoot
	}
	after, err := f.Stat()
	p, pe := parent.Stat()
	if err != nil || pe != nil || !os.SameFile(before, after) ||
		!own(after, dir) || p.Sys().(*syscall.Stat_t).Dev != after.Sys().(*syscall.Stat_t).Dev {
		f.Close()
		return nil, ErrRoot
	}
	return f, nil
}

func bounded(dir *os.File, name string, max int) ([]byte, error) {
	f, err := leaf(dir, name, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || before.Size() < 1 || before.Size() > int64(max) {
		return nil, ErrEvidence
	}
	got, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	after, ae := f.Stat()
	named, ne := os.Lstat(fdChild(dir, name))
	if err != nil || ae != nil || ne != nil || !os.SameFile(before, named) ||
		!os.SameFile(before, after) || !own(named, false) || !own(after, false) ||
		before.Size() != int64(len(got)) || after.Size() != before.Size() || len(got) > max ||
		before.Sys().(*syscall.Stat_t).Ctim != after.Sys().(*syscall.Stat_t).Ctim ||
		after.Sys().(*syscall.Stat_t).Ctim != named.Sys().(*syscall.Stat_t).Ctim {
		return nil, ErrEvidence
	}
	return got, nil
}

func exactNames(dir *os.File, a, b string) bool {
	d, err := leaf(dir, ".", true)
	if err != nil {
		return false
	}
	defer d.Close()
	names, err := d.Readdirnames(3)
	return (err == nil || errors.Is(err, io.EOF)) && len(names) == 2 &&
		(names[0] == a && names[1] == b || names[0] == b && names[1] == a)
}

// A renamed older sealed fixture is still not an unmanaged ancestor.
// Ascend from the already verified descriptor rather than trusting text.
func unmanagedParent(parent *os.File) bool {
	d, err := os.OpenFile(fdChild(parent, "."), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer func() { d.Close() }()
	for hop := 0; hop < 512; hop++ {
		for _, marker := range []string{".noust-artifact-fixture-v1", ".noust-deploy-fixture-v1"} {
			if _, err := os.Lstat(fdChild(d, marker)); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		next, err := os.OpenFile(fdChild(d, ".."), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return false
		}
		i, ie := d.Stat()
		j, je := next.Stat()
		if ie != nil || je != nil || os.SameFile(i, j) {
			next.Close()
			return ie == nil && je == nil
		}
		d.Close()
		d = next
	}
	return false
}

func privateParent(name string, re *regexp.Regexp) (*os.File, error) {
	if !samplePath(name, re) {
		return nil, ErrRoot
	}
	p, err := protectedpath.OpenParent(name)
	if err != nil {
		return nil, ErrRoot
	}
	if !unmanagedParent(p) {
		p.Close()
		return nil, ErrRoot
	}
	return p, nil
}

func newRoot(parent *os.File, name string) (*os.File, error) {
	pin, err := protectedpath.CaptureParent(parent)
	if err != nil || !unmanagedParent(parent) {
		return nil, ErrRoot
	}
	namedParent, err := protectedpath.OpenPinnedParent(name, pin)
	if err != nil {
		return nil, ErrRoot
	}
	namedParent.Close()
	if os.Mkdir(fdChild(parent, filepath.Base(name)), 0700) != nil {
		return nil, ErrRoot
	}
	d, err := leaf(parent, filepath.Base(name), true)
	if err != nil {
		return nil, err
	}
	if _, err := namedScope(d, name); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func openRoot(name string, re *regexp.Regexp) (*os.File, *os.File, error) {
	p, err := privateParent(name, re)
	if err != nil {
		return nil, nil, err
	}
	f, err := leaf(p, filepath.Base(name), true)
	if err != nil {
		p.Close()
		return nil, nil, err
	}
	if _, err := namedScope(f, name); err != nil {
		p.Close()
		f.Close()
		return nil, nil, err
	}
	return p, f, nil
}

func unusedParent(name string, re *regexp.Regexp) (*os.File, error) {
	p, err := privateParent(name, re)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(fdChild(p, filepath.Base(name))); !errors.Is(err, os.ErrNotExist) {
		p.Close()
		return nil, ErrRoot
	}
	return p, nil
}

func namedScope(root *os.File, path string) (string, error) {
	i, err := root.Stat()
	named, nerr := os.Lstat(path)
	if err != nil || nerr != nil || !os.SameFile(i, named) || !own(i, true) || !own(named, true) {
		return "", ErrRoot
	}
	s := i.Sys().(*syscall.Stat_t)
	return digest([]byte(fmt.Sprintf("noust/pg-rehearsal-root/v1\x00%d:%d:%d\x00%s", s.Uid, s.Dev, s.Ino, path))), nil
}

func put(dir *os.File, name string, data []byte) error {
	f, err := os.OpenFile(fdChild(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return ErrRoot
	}
	n, err := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err != nil || syncErr != nil || closeErr != nil || n != len(data) {
		return ErrRoot
	}
	return nil
}

func canonical(data []byte, v any) []byte {
	buf, _ := json.Marshal(v)
	return append(data, append(buf, '\n')...)
}

func captured(ctx context.Context, src string) (Plan, []Row, error) {
	if ctx == nil || ctx.Err() != nil {
		return Plan{}, nil, ErrRoot
	}
	p, d, err := openRoot(src, sourceName)
	if err != nil {
		return Plan{}, nil, err
	}
	defer p.Close()
	defer d.Close()
	meta, err := bounded(d, metaName, maxRecord)
	if err != nil {
		return Plan{}, nil, ErrMetadata
	}
	var m Metadata
	if json.Unmarshal(meta, &m) != nil || m.check() != nil ||
		!bytes.Equal(canonical(nil, m), meta) || !exactNames(d, metaName, m.FileName) {
		return Plan{}, nil, ErrMetadata
	}
	raw, err := bounded(d, m.FileName, m.StoredBytes)
	if err != nil {
		return Plan{}, nil, ErrEvidence
	}
	if _, err := namedScope(d, src); err != nil {
		return Plan{}, nil, err
	}
	plan, rows, err := checkBytes(ctx, m, raw)
	if err != nil {
		return Plan{}, nil, err
	}
	return plan, rows, nil
}

// Verify does real descriptor, gzip, digest and typed-data checks on one
// detached source. It changes no filesystem or database.
func Verify(ctx context.Context, src string) (Plan, error) {
	p, _, err := captured(ctx, src)
	return p, err
}

const seedPlain = `--
-- PostgreSQL database dump
--
\restrict FixtureToken42
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

CREATE TABLE public.noust_fixture_rows (
    id integer NOT NULL,
    label text
);

COPY public.noust_fixture_rows (id, label) FROM stdin;
30	fixture-Café
10	fixture-A\tvalue
20	\N
` + "40\t\n" + `50	fixture-backslash\\end
\.

-- PostgreSQL database dump complete
\unrestrict FixtureToken42
`

// Seed writes only the built-in disposable data. It cannot capture or open
// a real backup, and refuses even an empty existing destination.
func Seed(ctx context.Context, name, codec string) (Plan, error) {
	if ctx == nil || ctx.Err() != nil || !samplePath(name, sourceName) {
		return Plan{}, ErrRoot
	}
	p, err := unusedParent(name, sourceName)
	if err != nil {
		return Plan{}, err
	}
	defer p.Close()
	raw := []byte(seedPlain)
	base := DatabaseName + "_" + seedStamp + ".sql"
	switch codec {
	case "plain":
	case "gzip":
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		_, err := z.Write(raw)
		closeErr := z.Close()
		if err != nil || closeErr != nil {
			return Plan{}, ErrCodec
		}
		raw, base = b.Bytes(), base+".gz"
	default:
		return Plan{}, ErrCodec
	}
	m := Metadata{Schema: SourceSchema, Engine: "postgresql", Database: DatabaseName, Origin: "manual",
		Stamp: seedStamp, FileName: base, Compression: codec, StoredBytes: len(raw),
		StoredSHA256: digest(raw), ExpandedBytes: len(seedPlain), Rows: 5}
	expected, _, err := checkBytes(ctx, m, raw)
	if err != nil {
		return Plan{}, err
	}
	d, err := newRoot(p, name)
	if err != nil {
		return Plan{}, err
	}
	defer d.Close()
	if put(d, base, raw) != nil {
		return Plan{}, ErrRoot
	}
	copied, err := bounded(d, base, m.StoredBytes)
	if err != nil || !bytes.Equal(copied, raw) || ctx.Err() != nil {
		return Plan{}, ErrEvidence
	}
	if _, err := namedScope(d, name); err != nil || put(d, metaName, canonical(nil, m)) != nil ||
		d.Sync() != nil || p.Sync() != nil {
		return Plan{}, ErrRoot
	}
	return expected, nil
}

// Rehearse reads validated typed rows into an anonymous SQLite connection.
// Durable publication is a fresh file copy only, with receipt written last.
// Incoming SQL text is never passed to any interpreter or database.
func Rehearse(ctx context.Context, source, expect, target string) (Receipt, error) {
	if !ValidDigest(expect) || !samplePath(target, targetName) || !separate(source, target) {
		return Receipt{}, ErrReview
	}
	p, err := unusedParent(target, targetName)
	if err != nil {
		return Receipt{}, err
	}
	defer p.Close()
	plan, rows, err := captured(ctx, source)
	if err != nil {
		return Receipt{}, err
	}
	if plan.ReviewSHA256 != expect || ctx.Err() != nil {
		return Receipt{}, ErrReview
	}
	image, err := inMemoryRestore(ctx, rows, plan.RowsSHA256)
	if err != nil {
		return Receipt{}, err
	}
	if ctx.Err() != nil || len(image) < 100 || len(image) > MaxSnapshot || !bytes.HasPrefix(image, []byte(sqliteHeader)) {
		return Receipt{}, ErrRestore
	}
	d, err := newRoot(p, target)
	if err != nil {
		return Receipt{}, err
	}
	defer d.Close()
	scope, err := namedScope(d, target)
	if err != nil || put(d, snapshotName, image) != nil {
		return Receipt{}, ErrRestore
	}
	copied, err := bounded(d, snapshotName, len(image))
	if err != nil || !bytes.Equal(copied, image) || ctx.Err() != nil {
		return Receipt{}, ErrRestore
	}
	r := Receipt{Schema: ReceiptSchema, Method: restoreMethod, Plan: plan, SnapshotBytes: len(image),
		SnapshotSHA256: digest(image), RootSHA256: scope}
	r.ReceiptSHA256 = r.seal()
	if latest, err := namedScope(d, target); err != nil || latest != scope ||
		put(d, receiptName, canonical(nil, r)) != nil || d.Sync() != nil || p.Sync() != nil {
		return Receipt{}, ErrRestore
	}
	return r, nil
}

func Readback(ctx context.Context, target, expect string) (Receipt, error) {
	if ctx == nil || ctx.Err() != nil || !ValidDigest(expect) {
		return Receipt{}, ErrReview
	}
	p, d, err := openRoot(target, targetName)
	if err != nil {
		return Receipt{}, err
	}
	defer p.Close()
	defer d.Close()
	scope, err := namedScope(d, target)
	if err != nil || !exactNames(d, receiptName, snapshotName) {
		return Receipt{}, ErrReview
	}
	b, err := bounded(d, receiptName, maxRecord)
	if err != nil {
		return Receipt{}, ErrReview
	}
	var r Receipt
	if json.Unmarshal(b, &r) != nil || r.Schema != ReceiptSchema || r.Method != restoreMethod ||
		r.RootSHA256 != scope || !r.Plan.valid() ||
		r.SnapshotBytes < 100 || r.SnapshotBytes > MaxSnapshot || !ValidDigest(r.SnapshotSHA256) ||
		r.ReceiptSHA256 != expect || r.seal() != expect || !bytes.Equal(canonical(nil, r), b) {
		return Receipt{}, ErrReview
	}
	data, err := bounded(d, snapshotName, r.SnapshotBytes)
	if err != nil || len(data) != r.SnapshotBytes || !bytes.HasPrefix(data, []byte(sqliteHeader)) ||
		digest(data) != r.SnapshotSHA256 || ctx.Err() != nil {
		return Receipt{}, ErrEvidence
	}
	if latest, err := namedScope(d, target); err != nil || latest != scope {
		return Receipt{}, ErrReview
	}
	return r, nil
}
