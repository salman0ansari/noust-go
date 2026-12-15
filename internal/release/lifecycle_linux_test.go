// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	root, source string
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func invoke(t *testing.T, want int, args ...string) []byte {
	t.Helper()
	var out, stderr bytes.Buffer
	code := Run(context.Background(), args, &out, &stderr)
	if code != want || (want != 0 && (out.Len() != 0 || stderr.Len() == 0)) ||
		(want == 0 && (!json.Valid(out.Bytes()) || stderr.Len() != 0)) {
		t.Fatalf("%q: exit %d, want %d; out=%q stderr=%q", args, code, want, out.String(), stderr.String())
	}
	return out.Bytes()
}

func (f fixture) run(t *testing.T, want int, op string, args ...string) []byte {
	t.Helper()
	return invoke(t, want, append([]string{op, "--root", f.root}, args...)...)
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("private release fixtures require a non-root account")
	}
	dir := t.TempDir()
	f := fixture{filepath.Join(dir, "app"), filepath.Join(dir, "dist")}
	must(t, os.Mkdir(f.source, 0755))
	must(t, os.Mkdir(filepath.Join(f.source, "assets"), 0755))
	must(t, os.WriteFile(filepath.Join(f.source, "assets", "app.css"), []byte("body{}"), 0644))
	f.page(t, "hello")
	f.run(t, 0, "init")
	return f
}

func (f fixture) page(t *testing.T, content string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(f.source, "index.html"), []byte(content), 0644))
}

func (f fixture) status(t *testing.T) inventory {
	t.Helper()
	var inv inventory
	must(t, json.Unmarshal(f.run(t, 0, "status"), &inv))
	return inv
}

func (f fixture) plan(t *testing.T) result {
	t.Helper()
	var res result
	must(t, json.Unmarshal(f.run(t, 0, "plan", "--source", f.source), &res))
	return res
}

func (f fixture) stage(t *testing.T, content string) string {
	t.Helper()
	f.page(t, content)
	plan := f.plan(t)
	var staged result
	must(t, json.Unmarshal(f.run(t, 0, "stage", "--source", f.source, "--sha256", plan.SHA256, "--commit", "abcdef12345"), &staged))
	if !validID(staged.ID) || !strings.Contains(staged.ID, "-abcdef1") || !staged.Changed ||
		staged.artifact != plan.artifact || staged.Files != 2 || staged.Bytes != int64(len(content)+6) {
		t.Fatalf("bad staged result: %+v", staged)
	}
	return staged.ID
}

func (f fixture) active(t *testing.T, id string) {
	t.Helper()
	link, err := os.Readlink(filepath.Join(f.root, "current"))
	if id == "" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected current: %q, %v", link, err)
		}
	} else if err != nil || link != "releases/"+id {
		t.Fatalf("current=%q error=%v, want %s", link, err, id)
	}
	if current := f.status(t).Current; current != id {
		t.Fatalf("status current %q, want %q", current, id)
	}
}

func TestCLIStaticLifecycle(t *testing.T) {
	f := newFixture(t)
	f.run(t, 1, "init")
	p := f.plan(t)
	if p.Changed || !digestRE.MatchString(p.SHA256) || !strings.HasSuffix(p.ID, "-nogit") || len(f.status(t).Releases) != 0 {
		t.Fatalf("bad plan: %+v", p)
	}
	first := f.stage(t, "first")
	f.active(t, "")
	f.run(t, 1, "rollback")
	f.run(t, 0, "activate", "--id", first)
	f.active(t, first)
	f.run(t, 1, "rollback")
	skipped := f.stage(t, "staged only")
	second := f.stage(t, "second")
	f.run(t, 0, "verify", "--id", second)
	f.active(t, first)
	f.run(t, 0, "activate", "--id", second)
	f.active(t, second)
	f.run(t, 1, "rollback", "--id", skipped)
	f.active(t, second)
	var noChange result
	must(t, json.Unmarshal(f.run(t, 0, "activate", "--id", second), &noChange))
	if noChange.Changed {
		t.Fatal("idempotent activation reported a change")
	}
	f.run(t, 0, "rollback")
	f.active(t, first)
	f.run(t, 0, "rollback", "--id", second)
	f.active(t, second)
	f.page(t, "later source edit")
	for id, want := range map[string]string{first: "first", second: "second", skipped: "staged only"} {
		data, err := os.ReadFile(filepath.Join(f.root, "releases", id, "index.html"))
		must(t, err)
		if string(data) != want {
			t.Fatalf("release %s changed", id)
		}
	}
	rows := f.status(t).Releases
	if len(rows) != 3 || rows[0].ID != second || rows[1].ID != skipped || rows[1].Served || rows[2].ID != first || !rows[2].Served {
		t.Fatalf("bad release inventory: %+v", rows)
	}
}

func TestPinnedSourceAndCorruptArtifact(t *testing.T) {
	f := newFixture(t)
	first := f.stage(t, "stable")
	f.run(t, 0, "activate", "--id", first)
	p := f.plan(t)
	f.page(t, "mutated")
	f.run(t, 1, "stage", "--source", f.source, "--sha256", p.SHA256)
	if len(f.status(t).Releases) != 1 {
		t.Fatal("changed source published")
	}
	bad := f.stage(t, "candidate")
	path := filepath.Join(f.root, "releases", bad, "assets", "app.css")
	must(t, os.WriteFile(path, []byte("other!"), 0600))
	f.run(t, 1, "verify", "--id", bad)
	f.run(t, 1, "activate", "--id", bad)
	f.active(t, first)
	good := f.stage(t, "second")
	f.run(t, 0, "activate", "--id", good)
	must(t, os.WriteFile(filepath.Join(f.root, "releases", first, "index.html"), []byte("tampered"), 0600))
	f.run(t, 1, "rollback")
	f.active(t, good)
}

func TestPostSwitchRecoveryAndExclusiveLock(t *testing.T) {
	f := newFixture(t)
	first := f.stage(t, "first")
	second := f.stage(t, "second")
	fail := func(op, target, old string, cancelDuring bool) {
		t.Helper()
		s, err := openStore(f.root)
		must(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		seen := false
		_, err = s.switchRelease(ctx, request{op: op, id: target}, func(_ context.Context, id string, a artifact) error {
			seen = true
			link, err := os.Readlink(filepath.Join(f.root, "current"))
			if err != nil || link != "releases/"+target || id != target || a.IndexBytes <= 0 {
				t.Fatalf("gate did not see selected release: %q", link)
			}
			// A second CLI invocation cannot inspect or replace an unconfirmed link.
			f.run(t, 1, "status")
			f.run(t, 1, "activate", "--id", target)
			if cancelDuring {
				cancel()
				return nil
			}
			return errors.New("unhealthy fixture")
		})
		s.close()
		if !seen || err == nil || !strings.Contains(err.Error(), "original selection restored") {
			t.Fatalf("did not restore selection on failed %s: %v", op, err)
		}
		f.active(t, old)
	}
	fail("activate", first, "", false)
	f.run(t, 0, "activate", "--id", first)
	fail("activate", second, first, false)
	fail("activate", second, first, true)
	if f.status(t).Releases[0].Served {
		t.Fatal("unhealthy release marked served")
	}
	f.run(t, 0, "activate", "--id", second)
	fail("rollback", first, second, false)
	f.run(t, 0, "rollback")
	f.active(t, first)
}

func TestNumericSequenceAndDates(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := &store{}
	for i := 1; i <= 12; i++ {
		id, err := s.nextID(now, "")
		must(t, err)
		want := "20260102-030405-nogit"
		if i > 1 {
			want += fmt.Sprintf("-%d", i)
		}
		if !validID(id) || id != want {
			t.Fatalf("bad id %q, want %q", id, want)
		}
		s.Releases = append([]record{{ID: id}}, s.Releases...)
	}
	if _, err := s.nextID(now.Add(-time.Second), ""); err == nil {
		t.Fatal("clock regression accepted")
	}
	s.Releases = make([]record, maxReleases)
	if _, err := s.nextID(now, ""); err == nil {
		t.Fatal("exceeded release limit")
	}
	for _, id := range []string{"20260229-000000-nogit", "20261213-123000-nogit-0", "20261213-250000-a123bbb", "../../abc", "00000101-000001-nogit"} {
		if validID(id) {
			t.Fatalf("invalid id accepted %q", id)
		}
	}
}

// An observer that does not participate in the CLI lock should see an old
// or a new complete page, never a missing or partially-written file.
func TestReadersSeeWholeStaticTrees(t *testing.T) {
	f := newFixture(t)
	a := f.stage(t, "one")
	b := f.stage(t, "two")
	f.run(t, 0, "activate", "--id", a)
	stop := make(chan struct{})
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
				data, err := os.ReadFile(filepath.Join(f.root, "current", "index.html"))
				if err != nil || (string(data) != "one" && string(data) != "two") {
					done <- fmt.Errorf("incomplete read %q: %v", data, err)
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		must(t, <-done)
	}()
	<-started
	for range 6 {
		f.run(t, 0, "activate", "--id", b)
		f.run(t, 0, "rollback")
	}
}

func TestDigestFormat(t *testing.T) {
	f := newFixture(t)
	must(t, os.Remove(filepath.Join(f.source, "assets", "app.css")))
	must(t, os.Remove(filepath.Join(f.source, "assets")))
	f.page(t, "first")
	const want = "30879d44c7c8d951267e5ee39bbf4fdbaf95a91bda61004452a21677b2b82a18"
	if got := f.plan(t).SHA256; got != want {
		t.Fatalf("digest format changed: %s", got)
	}
}
