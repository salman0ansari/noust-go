// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func switchFixture(t *testing.T) (fixture, *store, switchFrame) {
	t.Helper()
	f := newFixture(t)
	before := f.stage(t, "first")
	f.run(t, 0, "activate", "--id", before)
	target := f.stage(t, "second")
	s, err := openStore(f.root)
	must(t, err)
	j := switchFrame{
		Phase: switchPrepared, Before: before, BeforeHash: s.lookup(before).SHA256,
		Target: target, TargetHash: s.lookup(target).SHA256,
	}
	return f, s, j
}

func readRecovery(t *testing.T, f fixture) Recovery {
	t.Helper()
	var got struct {
		LocalOnly bool `json:"local_only"`
		Recovery
	}
	must(t, json.Unmarshal(f.run(t, 0, "recover-local"), &got))
	if !got.LocalOnly {
		t.Fatal("unexpected recovery scope")
	}
	return got.Recovery
}

func TestRecoverCleanAndUnjournaledCurrent(t *testing.T) {
	f := newFixture(t)
	if got := readRecovery(t, f); got != (Recovery{Outcome: "none"}) {
		t.Fatalf("new store did not report clean: %+v", got)
	}
	id := f.stage(t, "unserved")
	link := filepath.Join(f.root, "current")
	must(t, os.Symlink("releases/"+id, link))
	f.run(t, 1, "recover-local")
	actual, err := os.Readlink(link)
	must(t, err)
	if actual != "releases/"+id {
		t.Fatal("unjournaled selection was changed")
	}
}

func TestResumeSwitchScratchAndCleanup(t *testing.T) {
	for _, phase := range []string{
		"draft-before-intent", "link-before-rename", "acceptance-draft",
		"restored-before-cleanup", "receipt-draft", "receipted-before-cleanup",
	} {
		t.Run(phase, func(t *testing.T) {
			f, s, j := switchFixture(t)
			defer s.close()
			current, outcome := j.Before, "restored"
			if phase == "draft-before-intent" {
				raw, err := s.encodeFrame(j)
				must(t, err)
				must(t, put(s.root, switchDraftName, raw))
				outcome = "none"
			} else {
				must(t, s.persistFrame(j))
				must(t, s.reserveFallback(j))
				if phase == "link-before-rename" {
					must(t, os.Symlink("releases/"+j.Target, child(s.root, switchLinkName)))
				} else {
					must(t, s.moveSelection(j.Before, j.Target))
					switch phase {
					case "acceptance-draft":
						j.Phase = switchAccepted
						raw, err := s.encodeFrame(j)
						must(t, err)
						must(t, put(s.root, switchDraftName, raw[:len(raw)-2]))
					case "restored-before-cleanup":
						must(t, s.restoreSelection(j))
					case "receipt-draft", "receipted-before-cleanup":
						j.Phase = switchAccepted
						must(t, s.persistFrame(j))
						if phase == "receipt-draft" {
							must(t, put(s.root, switchReceiptName, s.seal("served", j.Target, j.TargetHash)[:50]))
						} else {
							must(t, s.durableReceipt(j))
							must(t, s.discardFallback(j))
						}
						current, outcome = j.Target, "completed"
					}
				}
			}
			s.close()
			f.run(t, 1, "status")
			if got := readRecovery(t, f); got != (Recovery{Outcome: outcome, Current: current}) {
				t.Fatalf("unexpected recovery: %+v", got)
			}
			f.active(t, current)
			if got := readRecovery(t, f); got != (Recovery{Outcome: "none", Current: current}) {
				t.Fatalf("repeated recovery was not clean: %+v", got)
			}
			served := false
			for _, r := range f.status(t).Releases {
				if r.ID == j.Target {
					served = r.Served
				}
			}
			if served != (outcome == "completed") {
				t.Fatal("receipt did not match durable acceptance")
			}
		})
	}
}

// Record only the inert test fixture's own state. Never follow current,
// fallback or scratch symlinks, including deliberately foreign targets.
func switchImages(t *testing.T, f fixture) map[string]string {
	t.Helper()
	result := map[string]string{}
	must(t, filepath.WalkDir(f.root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			result[path] = "LINK:" + target
			return err
		}
		data, err := os.ReadFile(path)
		result[path] = "FILE:" + string(data)
		return err
	}))
	return result
}

func TestRecoverRefusesUnprovedOrAmbiguousScratch(t *testing.T) {
	const private = "PRIVATE-STATIC-RECOVERY"
	for _, kind := range []string{
		"lone-torn-draft", "foreign-journal", "unexpected-receipt-draft",
		"missing-fallback", "impossible-link-plus-draft", "bad-previous-bytes",
	} {
		t.Run(kind, func(t *testing.T) {
			f, s, j := switchFixture(t)
			defer s.close()
			switch kind {
			case "lone-torn-draft":
				must(t, put(s.root, switchDraftName, private))
			case "foreign-journal":
				// Reuse even the key in another inode: local MAC alone must
				// not allow a different root's intent to be replayed here.
				other := newFixture(t)
				second, err := openStore(other.root)
				must(t, err)
				clear(second.key)
				second.key = append([]byte(nil), s.key...)
				seal, err := second.encodeFrame(j)
				second.close()
				must(t, err)
				must(t, put(s.root, switchJournalName, seal))
			default:
				must(t, s.persistFrame(j))
				must(t, s.reserveFallback(j))
				must(t, s.moveSelection(j.Before, j.Target))
				switch kind {
				case "unexpected-receipt-draft":
					j.Phase = switchAccepted
					must(t, s.persistFrame(j))
					must(t, put(s.root, switchReceiptName, private))
				case "missing-fallback":
					must(t, os.Remove(child(s.root, switchFallbackName)))
				case "impossible-link-plus-draft":
					j.Phase = switchAccepted
					raw, err := s.encodeFrame(j)
					must(t, err)
					must(t, put(s.root, switchDraftName, raw))
					must(t, os.Symlink("releases/"+j.Before, child(s.root, switchLinkName)))
				case "bad-previous-bytes":
					must(t, os.WriteFile(filepath.Join(f.root, "releases", j.Before, "index.html"), []byte(private), 0600))
				}
			}
			s.close()
			initial := switchImages(t, f)
			var out, stderr bytes.Buffer
			var w PrivateWorkspace
			w.Root = f.root
			got, err := w.Recover(context.Background())
			if !errors.Is(err, errJournal) || got != (Recovery{}) {
				t.Fatal("inconsistent root returned a recovery")
			}
			if code := Run(context.Background(), []string{"recover-local", "--root", f.root}, &out, &stderr); code != 1 ||
				out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), f.root) || strings.Contains(stderr.String(), private) {
				t.Fatal("refusal returned sensitive detail or a partial result")
			}
			if !reflect.DeepEqual(switchImages(t, f), initial) {
				t.Fatal("refused recovery mutated fixture state")
			}
		})
	}
}
