// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package dbbackupfixture

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func mustDB(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func privateSample(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary owner of the private fixture")
	}
	dir, err := os.MkdirTemp("/tmp", "noust-db-verify-")
	mustDB(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func absentDB(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused action created output")
	}
}

func inspectOwnSQLite(t *testing.T, path string, plan Plan) {
	t.Helper()
	// Only the exact, freshly produced test-owned binary is consumed
	// here. The CLI's general readback never opens a file as a database.
	var u url.URL
	u.Scheme, u.Path, u.RawQuery = "file", path, "mode=ro&immutable=1"
	db, err := sql.Open("sqlite3", u.String())
	mustDB(t, err)
	defer db.Close()
	q, err := db.Query("SELECT id, label FROM restored_fixture ORDER BY id")
	mustDB(t, err)
	defer q.Close()
	got := make([]Row, 0)
	for q.Next() {
		var r Row
		mustDB(t, q.Scan(&r.ID, &r.Label))
		got = append(got, r)
	}
	mustDB(t, q.Err())
	val := func(s string) *string { return &s }
	want := []Row{{ID: 10, Label: val("fixture-A\tvalue")}, {ID: 20}, {ID: 30, Label: val("fixture-Café")},
		{ID: 40, Label: val("")}, {ID: 50, Label: val("fixture-backslash\\end")}}
	if !reflect.DeepEqual(got, want) || rowDigest(got) != plan.RowsSHA256 {
		t.Fatal("persisted SQLite data did not match the typed reviewed rows")
	}
}

func TestSeedVerifyRehearseAndReadbackExactBytes(t *testing.T) {
	ctx := context.Background()
	var seen string
	for _, encoding := range []string{"plain", "gzip"} {
		t.Run(encoding, func(t *testing.T) {
			dir := privateSample(t)
			root := filepath.Join(dir, "noust-pg-backup-sample")
			target := filepath.Join(dir, "noust-pg-rehearsal-sample")
			p, err := Seed(ctx, root, encoding)
			mustDB(t, err)
			got, err := Verify(ctx, root)
			mustDB(t, err)
			if p != got || !p.valid() || got.Metadata.Rows != 5 {
				t.Fatal("verification did not see exactly the declared backup")
			}
			if _, err := Seed(ctx, root, encoding); !errors.Is(err, ErrRoot) {
				t.Fatal("seed overwrote or adopted a prior source")
			}
			if _, err := Rehearse(ctx, root, strings.Repeat("a", 64), target); !errors.Is(err, ErrReview) {
				t.Fatal("mismatched review restored a fixture")
			}
			absentDB(t, target)
			receipt, err := Rehearse(ctx, root, got.ReviewSHA256, target)
			mustDB(t, err)
			if receipt.Plan != got || receipt.Method != restoreMethod || !ValidDigest(receipt.ReceiptSHA256) {
				t.Fatal("missing exact logical restore evidence")
			}
			image := filepath.Join(target, snapshotName)
			inspectOwnSQLite(t, image, got)
			if seen != "" && seen != receipt.SnapshotSHA256 {
				t.Fatal("plain and gzip did not restore the same logical sample")
			}
			seen = receipt.SnapshotSHA256
			mustDB(t, os.Rename(root, root+"-away"))
			seenReceipt, err := Readback(ctx, target, receipt.ReceiptSHA256)
			mustDB(t, err)
			if receipt != seenReceipt {
				t.Fatal("self-contained readback relied on original dump")
			}
			mustDB(t, os.Rename(target, target+"-moved"))
			if _, err := Readback(ctx, target+"-moved", receipt.ReceiptSHA256); !errors.Is(err, ErrReview) {
				t.Fatal("fixture receipt transferred to a new physical scope")
			}
			mustDB(t, os.Rename(target+"-moved", target))
			data, err := os.ReadFile(image)
			mustDB(t, err)
			data[len(data)-1] ^= 1
			mustDB(t, os.WriteFile(image, data, 0600))
			if _, err := Readback(ctx, target, receipt.ReceiptSHA256); !errors.Is(err, ErrEvidence) {
				t.Fatal("snapshot corruption still read back as verified")
			}
		})
	}
}

func TestFilesystemAndReviewRefusalsBeforePublication(t *testing.T) {
	ctx := context.Background()
	dir := privateSample(t)
	root := filepath.Join(dir, "noust-pg-backup-sample")
	dst := filepath.Join(dir, "noust-pg-rehearsal-dst")
	p, err := Seed(ctx, root, "plain")
	mustDB(t, err)
	dump := filepath.Join(root, p.Metadata.FileName)
	before, err := os.ReadFile(dump)
	mustDB(t, err)
	m := filepath.Join(root, metaName)
	oldMeta, err := os.ReadFile(m)
	mustDB(t, err)

	// Even a consistent newly declared payload needs a fresh review.
	replaced := strings.Replace(string(before), "fixture-Café", "fixture-Nagar", 1)
	md := p.Metadata
	md.StoredBytes = len(replaced)
	md.ExpandedBytes = len(replaced)
	md.StoredSHA256 = digest([]byte(replaced))
	mustDB(t, os.WriteFile(dump, []byte(replaced), 0600))
	mustDB(t, os.WriteFile(m, canonical(nil, md), 0600))
	next, err := Verify(ctx, root)
	mustDB(t, err)
	if next.ReviewSHA256 == p.ReviewSHA256 {
		t.Fatal("new valid bytes did not invalidate the review")
	}
	if _, err := Rehearse(ctx, root, p.ReviewSHA256, dst); !errors.Is(err, ErrReview) {
		t.Fatal("changed declared backup accepted stale review")
	}
	absentDB(t, dst)

	mustDB(t, os.WriteFile(m, append(oldMeta, ' '), 0600))
	if _, err := Verify(ctx, root); !errors.Is(err, ErrMetadata) {
		t.Fatal("ambiguous metadata escaped canonical check")
	}
	mustDB(t, os.WriteFile(m, oldMeta, 0600))
	mustDB(t, os.WriteFile(dump, before, 0600))
	link := filepath.Join(dir, "test-only-dump-link")
	mustDB(t, os.Link(dump, link))
	if _, err := Rehearse(ctx, root, p.ReviewSHA256, dst); !errors.Is(err, ErrEvidence) {
		t.Fatal("hardlinked dump accepted")
	}
	absentDB(t, dst)
	mustDB(t, os.Remove(link))
	mustDB(t, os.Rename(dump, link))
	mustDB(t, os.Symlink(link, dump))
	if _, err := Verify(ctx, root); !errors.Is(err, ErrEvidence) {
		t.Fatal("dump symlink followed")
	}
	mustDB(t, os.Remove(dump))
	mustDB(t, os.Rename(link, dump))
	mustDB(t, os.Mkdir(dst, 0700))
	if _, err := Rehearse(ctx, root, p.ReviewSHA256, dst); !errors.Is(err, ErrRoot) {
		t.Fatal("restore adopted an existing directory")
	}
	list, err := os.ReadDir(dst)
	mustDB(t, err)
	if len(list) != 0 {
		t.Fatal("existing target was altered")
	}
}

func TestRehearsalSingleWinnerAndPartialReadbackRefusal(t *testing.T) {
	ctx := context.Background()
	dir := privateSample(t)
	root := filepath.Join(dir, "noust-pg-backup-src")
	dst := filepath.Join(dir, "noust-pg-rehearsal-dst")
	p, err := Seed(ctx, root, "gzip")
	mustDB(t, err)
	var wg sync.WaitGroup
	c := make(chan Receipt, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := Rehearse(ctx, root, p.ReviewSHA256, dst)
			if err == nil {
				c <- r
			} else if !errors.Is(err, ErrRoot) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(c)
	if len(c) != 1 {
		t.Fatal("fresh target did not have exactly one owner")
	}
	r := <-c
	_, err = Readback(ctx, dst, r.ReceiptSHA256)
	mustDB(t, err)
	mustDB(t, os.Rename(filepath.Join(dst, receiptName), filepath.Join(dir, "unpublished-receipt")))
	if _, err := Readback(ctx, dst, r.ReceiptSHA256); !errors.Is(err, ErrReview) {
		t.Fatal("an unpublished or interrupted output did not fail closed")
	}
}

func TestRefuseEvenRenamedForeignFixtureAncestor(t *testing.T) {
	ctx := context.Background()
	p := privateSample(t)
	source := filepath.Join(p, "noust-pg-backup-src")
	plan, err := Seed(ctx, source, "plain")
	mustDB(t, err)
	for _, marker := range []string{".noust-artifact-fixture-v1", ".noust-deploy-fixture-v1"} {
		t.Run(marker, func(t *testing.T) {
			workspace := filepath.Join(p, "arbitrarily-renamed-workspace")
			child := filepath.Join(workspace, "private")
			mustDB(t, os.MkdirAll(child, 0700))
			mustDB(t, os.WriteFile(filepath.Join(workspace, marker), []byte("fixture identity"), 0600))
			target := filepath.Join(child, "noust-pg-rehearsal-forbidden")
			if _, err := Rehearse(ctx, source, plan.ReviewSHA256, target); !errors.Is(err, ErrRoot) {
				t.Fatal("would write inside an existing foreign fixture after it was renamed")
			}
			absentDB(t, target)
			noSeed := filepath.Join(child, "noust-pg-backup-forbidden")
			if _, err := Seed(ctx, noSeed, "plain"); !errors.Is(err, ErrRoot) {
				t.Fatal("would seed inside an existing foreign fixture")
			}
			absentDB(t, noSeed)
			mustDB(t, os.Rename(workspace, workspace+marker))
		})
	}
}
